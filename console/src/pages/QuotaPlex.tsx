import { useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import * as api from '../api/quota'
import { formatCount, formatMoney } from '../api/usage'
import { useAuth } from '../hooks/useAuth'
import { scopeAllowed } from '../hooks/useAccess'
import ShortId from '../components/ShortId'
import { Button, Code, CodeBlock, DescriptionList, EmptyState, Field, LoadError, Loading, Notice, Pager, Panel, Section, Stat, Table, Td, Th, Time, inputClass, selectClass, textareaClass, ReloadButton } from '../components/ui'

function Details({ value }: { value: unknown }) { return <CodeBlock maxHeight="md">{JSON.stringify(value, null, 2)}</CodeBlock> }

// What tells records of one kind apart. Each field reads one path of the stored record; a missing or malformed
// value reads "unknown", never 0. A table shows the `columns`; an opened record shows `detail` as well.
// An `amount` is in the units of a policy meter: the record names the meter (`meter`) or a budget rule whose meter
// it is (`rule`). Money is shown in its currency at the meter's scale; a meter the active policy does not define
// leaves the unit unknown, and the raw figure is shown with that said.
type Format = 'text' | 'count' | 'time' | 'yes-no' | 'id' | 'amount'
interface Field { label: string; path: string[]; format?: Format; meter?: string[]; rule?: string[] }
const f = (label: string, path: string, format: Format = 'text'): Field => ({ label, path: path.split('.'), format })
const amount = (label: string, path: string, by: { meter?: string; rule?: string }): Field => ({ label, path: path.split('.'), format: 'amount', meter: by.meter?.split('.'), rule: by.rule?.split('.') })
const reached = (value: unknown, path: string[]): unknown => path.reduce<unknown>((at, key) => (at !== null && typeof at === 'object' ? (at as Record<string, unknown>)[key] : undefined), value)
const UNKNOWN = <span className="text-muted">unknown</span>
const isNumeric = (field: Field) => field.format === 'count' || field.format === 'amount'
interface Meters { byId: Record<string, api.QuotaMeter>; byRule: Record<string, string> }
const metersOf = (policy: api.QuotaPolicy | null): Meters => ({
  byId: policy?.policy.meters ?? {},
  byRule: Object.fromEntries((policy?.policy.budgets ?? []).flatMap(b => (b && typeof b === 'object' && typeof (b as { id?: unknown }).id === 'string' && typeof (b as { meter_id?: unknown }).meter_id === 'string') ? [[(b as { id: string }).id, (b as { meter_id: string }).meter_id]] : [])),
})
function renderAmount(raw: number, meter: api.QuotaMeter | undefined): ReactNode {
  if (!meter) return <>{formatCount(raw)} <span className="text-muted">unit unknown</span></>
  if (meter.unit !== 'money') return formatCount(raw)
  try { return `${meter.currency ?? '?'} ${formatMoney(String(raw), meter.scale ?? 0)}` } catch { return UNKNOWN }
}
function renderField(value: unknown, field: Field, meters: Meters): ReactNode {
  const raw = reached(value, field.path)
  switch (field.format) {
    case 'count': return typeof raw === 'number' && Number.isFinite(raw) ? formatCount(raw) : UNKNOWN
    case 'amount': {
      if (typeof raw !== 'number' || !Number.isFinite(raw)) return UNKNOWN
      const named = field.meter ? reached(value, field.meter) : undefined
      const rule = field.rule ? reached(value, field.rule) : undefined
      const meterID = typeof named === 'string' ? named : typeof rule === 'string' ? meters.byRule[rule] : undefined
      return renderAmount(raw, meterID ? meters.byId[meterID] : undefined)
    }
    case 'yes-no': return typeof raw === 'boolean' ? (raw ? 'yes' : 'no') : UNKNOWN
    case 'time': return typeof raw === 'string' && Number.isFinite(Date.parse(raw)) && !raw.startsWith('0001-') ? <Time value={raw} /> : UNKNOWN
    case 'id': return typeof raw === 'string' && raw !== '' ? <ShortId value={raw} /> : UNKNOWN
    default: return typeof raw === 'string' && raw !== '' ? raw : UNKNOWN
  }
}
const SPECS: Record<string, { columns: Field[]; detail: Field[] }> = {
  budgets: {
    columns: [f('Rule', 'rule_id'), f('Meter', 'meter_id'), amount('Consumed', 'consumed', { meter: 'meter_id' }), amount('Limit', 'limit', { meter: 'meter_id' })],
    detail: [f('Rule', 'rule_id'), f('Meter', 'meter_id'), f('Window start', 'window.start', 'time'), f('Window end', 'window.end', 'time'), ...['Limit', 'Consumed', 'Held', 'Credited', 'Debited'].map(l => amount(l, l.toLowerCase(), { meter: 'meter_id' })), f('Policy', 'limit_policy.id')],
  },
  loans: {
    columns: [f('Rule', 'info.request.rule_id'), amount('Amount', 'info.request.amount', { rule: 'info.request.rule_id' }), amount('Outstanding', 'info.outstanding', { rule: 'info.request.rule_id' }), f('State', 'info.state')],
    detail: [f('Rule', 'info.request.rule_id'), f('State', 'info.state'), amount('Amount', 'info.request.amount', { rule: 'info.request.rule_id' }), amount('Returned', 'info.returned', { rule: 'info.request.rule_id' }), amount('Outstanding', 'info.outstanding', { rule: 'info.request.rule_id' }), f('Granted', 'info.granted_at', 'time'), f('Expires', 'info.request.expires_at', 'time'), f('Lender rule', 'info.lender.rule_id'), f('Borrower rule', 'info.borrower.rule_id')],
  },
  attempts: {
    columns: [f('Resource', 'demand.target.resource_id'), f('Operation', 'demand.target.operation'), f('State', 'decision.state'), f('Dispatched', 'dispatch_at', 'time'), f('Admitted', 'admitted_at', 'time')],
    detail: [f('Resource', 'demand.target.resource_id'), f('Operation', 'demand.target.operation'), f('Access point', 'demand.target.access_point_id'), f('State', 'decision.state'), f('Reason', 'decision.reason'), f('Unknown because', 'unknown_reason'), f('Payer', 'decision.payer_id'), f('Admitted', 'admitted_at', 'time'), f('Dispatched', 'dispatch_at', 'time'), f('Dispatched by', 'dispatched_by'), f('Principal', 'demand.principal.id', 'id'), f('Request', 'demand.context.request_id')],
  },
  'terminal-work': {
    columns: [f('Attempt', 'ack.attempt_id', 'id'), f('Status', 'ack.status'), f('Last error', 'ack.last_error_code'), f('Tries', 'ack.attempts', 'count'), f('Settled', 'ack.settled_at', 'time')],
    detail: [f('Attempt', 'ack.attempt_id', 'id'), f('Status', 'ack.status'), f('Last error', 'ack.last_error_code'), f('Reason', 'ack.decision.reason'), f('Tries', 'ack.attempts', 'count'), f('Accepted', 'ack.accepted_at', 'time'), f('Settled', 'ack.settled_at', 'time'), f('Next try', 'ack.next_attempt_at', 'time'), f('Payer', 'ack.decision.payer_id')],
  },
  'terminal-pending': {
    columns: [f('Attempt', 'attempt_id', 'id'), f('Last error', 'last_error_code'), f('Accepted', 'accepted_at', 'time'), f('Next try', 'next_attempt_at', 'time')],
    detail: [f('Attempt', 'attempt_id', 'id'), f('Last error', 'last_error_code'), f('Accepted', 'accepted_at', 'time'), f('Next try', 'next_attempt_at', 'time'), f('Digest', 'digest', 'id')],
  },
  reconciliations: {
    columns: [f('Attempt', 'attempt_id', 'id'), f('Reason', 'reason'), f('Expires', 'expires_at', 'time'), f('Independent approval', 'independent_approval', 'yes-no')],
    detail: [f('Attempt', 'attempt_id', 'id'), f('Reason', 'reason'), f('Evidence', 'evidence_ref'), f('Independent approval', 'independent_approval', 'yes-no'), f('Created', 'created_at', 'time'), f('Expires', 'expires_at', 'time'), f('Requested by', 'requested_by.principal_id', 'id'), f('Digest', 'digest', 'id')],
  },
  schedulers: {
    columns: [f('Policy', 'policy.id'), f('Revision', 'policy.revision', 'count'), f('Shape', 'shape', 'id')],
    detail: [f('Policy', 'policy.id'), f('Revision', 'policy.revision', 'count'), f('Shape', 'shape', 'id'), f('Digest', 'digest', 'id')],
  },
  'scheduled-jobs': {
    columns: [f('Flow', 'status.flow_id'), f('State', 'status.state'), f('Deadline', 'status.deadline', 'time'), f('Attempt', 'status.attempt_id', 'id')],
    detail: [f('Flow', 'status.flow_id'), f('State', 'status.state'), f('Attempt', 'status.attempt_id', 'id'), f('Enqueued', 'status.enqueued_at', 'time'), f('Deadline', 'status.deadline', 'time'), f('Decision', 'status.decision.state')],
  },
  audit: {
    columns: [f('Action', 'action'), f('Resource', 'resource_id', 'id'), f('At', 'at', 'time'), f('By', 'administrator.principal_id', 'id')],
    detail: [f('Action', 'action'), f('Resource', 'resource_id'), f('At', 'at', 'time'), f('Principal', 'administrator.principal_id', 'id'), f('Actor', 'administrator.actor_id', 'id'), f('Request', 'administrator.request_id')],
  },
}
interface Opened { kind: string | null; id: string | null; value: unknown }
function RecordDetails({ opened, meters }: { opened: Opened; meters: Meters }) {
  const spec = opened.kind ? SPECS[opened.kind] : undefined
  const raw = <CodeBlock maxHeight="md">{JSON.stringify(opened.value, null, 2)}</CodeBlock>
  if (!spec) return raw
  return <div className="space-y-3">
    {opened.id && <p className="text-sm text-muted">Record <Code nowrap>{opened.id}</Code></p>}
    <DescriptionList items={spec.detail.map(field => ({ term: field.label, detail: renderField(opened.value, field, meters) }))} />
    <details><summary className="cursor-pointer text-sm text-fg">Raw record</summary><div className="mt-2">{raw}</div></details>
  </div>
}
const KINDS = ['budgets', 'loans', 'attempts', 'terminal-pending', 'terminal-work', 'reconciliations', 'schedulers', 'scheduled-jobs', 'audit']
const KIND_LABEL: Record<string, string> = { budgets: 'Budgets', loans: 'Loans', attempts: 'Attempts', 'terminal-pending': 'Waiting settlements', 'terminal-work': 'All settlements', reconciliations: 'Reconciliations', schedulers: 'Schedulers', 'scheduled-jobs': 'Scheduled jobs', audit: 'Audit' }
const ATTEMPT_STATES: { value: string; label: string }[] = [
  { value: '', label: 'All, finished included' },
  { value: 'admitted', label: 'Admitted' },
  { value: 'dispatching', label: 'Dispatching' },
  { value: 'unknown', label: 'Unknown' },
]
const AGES: { value: string; label: string }[] = [
  { value: '0s', label: 'Any age' },
  { value: '5m', label: 'Over 5 minutes' },
  { value: '1h', label: 'Over 1 hour' },
  { value: '24h', label: 'Over 24 hours' },
]
const BUSY = 'Another operation is in progress.'
const NO_POLICY = 'The active policy has not loaded.'
export default function QuotaPlex() {
  const { user } = useAuth()
  const scopes = user?.scopes ?? []
  const canRead = scopeAllowed(scopes, 'aiplex:quota:read')
  const canApprove = scopeAllowed(scopes, 'aiplex:quota:reconcile:approve')
  const [operationNonce, setOperationNonce] = useState('initial')
  const [policy, setPolicy] = useState<api.QuotaPolicy | null>(null)
  const meters = metersOf(policy)
  const [kind, setKind] = useState('budgets')
  const [attemptState, setAttemptState] = useState('')
  const [olderThan, setOlderThan] = useState('0s')
  const [page, setPage] = useState<api.Inventory | null>(null)
  // The cursors of the pages visited, so the list can go back: the last one is the page shown.
  const [afters, setAfters] = useState<string[]>([''])
  const after = afters[afters.length - 1]
  const [opened, setOpened] = useState<Opened | null>(null)
  // A result that is not an inventory record (a mutation answer, a policy artifact) shows as raw JSON only.
  const setDetail = (value: unknown) => setOpened({ kind: null, id: null, value })
  const [error, setError] = useState('')
  const [loadError, setLoadError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [revision, setRevision] = useState(0)
  const [attemptID, setAttemptID] = useState('')
  const [inspected, setInspected] = useState<Opened | null>(null)
  const [draft, setDraft] = useState('')
  const [artifact, setArtifact] = useState<unknown>(null)
  const [loanRule, setLoanRule] = useState('')
  const [loanAmount, setLoanAmount] = useState('')
  const [loanExpiry, setLoanExpiry] = useState('')
  const [returnID, setReturnID] = useState('')
  const [reason, setReason] = useState('')
  const [evidence, setEvidence] = useState('')
  const [usage, setUsage] = useState('{}')
  const [version, setVersion] = useState('')
  const [resourceID, setResourceID] = useState('')
  const [expires, setExpires] = useState('')
  const [planID, setPlanID] = useState('')
  const [review, setReview] = useState<api.Inspection | null>(null)
  const [confirmation, setConfirmation] = useState('')
  const [applyStarted, setApplyStarted] = useState(false)
  useEffect(() => {
    // Operators can inspect their own attempts without a tenant-wide read grant.
    if (!canRead) return
    let active = true
    setPage(null); setLoadError(null)
    const invReq = kind === 'attempts' && attemptState
      ? api.quotaInventory(kind, after, { state: attemptState, olderThan })
      : api.quotaInventory(kind, after)
    Promise.all([api.quotaPolicy(), invReq]).then(([p, rows]) => {
      if (!active) return
      setPolicy(p); setPage(rows); setLoadError(null)
    }).catch(e => { if (active) setLoadError(String(e instanceof Error ? e.message : e)) })
    return () => { active = false }
  }, [canRead, kind, after, attemptState, olderThan, revision])
  const operationOwner = JSON.stringify([user?.sub, user?.actor_id, policy?.policy.tenant_id])
  useEffect(() => { try { setOperationNonce(sessionStorage.getItem(`aiplex-quota-nonce:${operationOwner}`) ?? 'initial') } catch { setError('Browser operation storage is unavailable. Use the CLI for quota changes.') } }, [operationOwner])
  const operationScope = JSON.stringify([operationOwner, operationNonce])
  async function run(action: () => Promise<void>) {
    if (busy) return
    setBusy(true); setError('')
    try { await action() } catch (e) { setError(e instanceof Error ? e.message : String(e)) } finally { setBusy(false) }
  }
  async function inspectPlan(id: string) {
    const inspection = await api.quotaReconciliation(id)
    setReview(inspection); setPlanID(id); setConfirmation(''); setApplyStarted(Boolean(inspection.receipt))
  }
  const planLoaded = Boolean(policy)
  const expired = review ? new Date(review.plan.expires_at).getTime() <= Date.now() : false
  const applyReason = !review ? undefined
    : busy ? BUSY
    : applyStarted || Boolean(review.receipt) ? 'An apply was already started for this plan. Load the plan again to see its outcome.'
    : expired ? 'This plan has expired. Create a new plan.'
    : confirmation !== review.plan.digest ? 'Enter the reviewed digest exactly to enable this.'
    : undefined
  return <>
    {error && <Notice tone="denied" role="alert">{error}</Notice>}
    {!canRead && <Notice tone="unknown" role="note">
      You can inspect your own attempts and view budgets. Ask an administrator for <Code>aiplex:quota:read</Code> to see the active policy and tenant records.
    </Notice>}
    {canRead && policy && <section aria-label="Active quota policy" className="space-y-3">
      <p className="text-sm text-muted">Active policy <Code>{`${policy.policy.id} · revision ${policy.policy.revision}`}</Code></p>
      <div className="grid gap-4 sm:grid-cols-3">
        <Stat label="Budget rules" value={policy.policy.budgets?.length ?? 0} />
        <Stat label="Rate rules" value={policy.policy.rates?.length ?? 0} />
        <Stat label="Concurrency rules" value={policy.policy.concurrency?.length ?? 0} />
      </div>
    </section>}
    {canRead && <Section title="Records" description="Inspect what QuotaPlex holds for your tenant, one page at a time.">
      <div className="flex flex-wrap items-end gap-3">
        <Field label="Inventory" className="w-56">{c => <select {...c} className={selectClass} value={kind} onChange={e => { setKind(e.target.value); setAfters(['']) }}>{KINDS.map(k => <option key={k} value={k}>{KIND_LABEL[k] ?? k}</option>)}</select>}</Field>
        {kind === 'attempts' && <Field label="State" className="w-52">{c => <select {...c} className={selectClass} value={attemptState} onChange={e => { setAttemptState(e.target.value); setAfters(['']) }}>{ATTEMPT_STATES.map(o => <option key={o.value} value={o.value}>{o.label}</option>)}</select>}</Field>}
        {kind === 'attempts' && attemptState && <Field label="Age" className="w-44">{c => <select {...c} className={selectClass} value={olderThan} onChange={e => { setOlderThan(e.target.value); setAfters(['']) }}>{AGES.map(o => <option key={o.value} value={o.value}>{o.label}</option>)}</select>}</Field>}
        <ReloadButton onClick={() => setRevision(v => v + 1)} fetching={busy} />
      </div>
      {!page ? (loadError !== null ? <LoadError what="quota inventory" error={loadError} onRetry={() => setRevision(v => v + 1)} /> : <Loading label="Loading quota inventory" />) : <>
        <p className="text-xs text-muted">As of <Time value={page.as_of} /></p>
        {page.unaudited && <Notice tone="unknown">The first audit after an upgrade has not finished. Attempts that the earlier release left open may be missing here.</Notice>}
        {page.records.length === 0 ? <EmptyState>{!page.done ? 'No records on this page; choose Next to see more.' : afters.length > 1 ? 'No more records.' : 'No records of this kind.'}</EmptyState> : <Table caption="Quota records">
          <thead><tr><Th>Record</Th>{SPECS[kind]?.columns.map(c => <Th key={c.label} align={isNumeric(c) ? 'right' : undefined}>{c.label}</Th>)}</tr></thead>
          <tbody>{page.records.map(record => <tr key={record.id}>
            <Td mono><Button variant="link" title={record.id} onClick={() => { setOpened({ kind, id: record.id, value: record.value }); if (kind === 'reconciliations') void run(() => inspectPlan(record.id)) }}><span className="sr-only">Show details of</span>{' '}<ShortId value={record.id} /></Button></Td>
            {SPECS[kind]?.columns.map(c => <Td key={c.label} numeric={isNumeric(c)}>{renderField(record.value, c, meters)}</Td>)}
          </tr>)}</tbody>
        </Table>}
        <Pager page={afters.length} hasPrevious={afters.length > 1} hasNext={!page.done} disabled={busy} onPrevious={() => setAfters(a => a.slice(0, -1))} onNext={() => setAfters(a => [...a, page.next_after_id ?? ''])} />
      </>}
      {opened && <RecordDetails opened={opened} meters={meters} />}
    </Section>}
    <Section title="Inspect an attempt" description="Unknown work retains its hold. A timeout does not establish zero usage.">
      <form className="flex flex-wrap items-end gap-3" onSubmit={event => {
        event.preventDefault()
        const id = attemptID.trim()
        if (!id) return
        void run(async () => {
          setInspected(null)
          setInspected({ kind: 'attempts', id, value: await api.quotaAttempt(id) })
        })
      }}>
        <Field label="Attempt ID" className="w-72">{c => <input {...c} className={inputClass} value={attemptID} onChange={e => setAttemptID(e.target.value)} />}</Field>
        <Button type="submit" disabled={busy} disabledReason={!attemptID.trim() ? 'Enter an attempt ID.' : undefined}>Inspect attempt</Button>
      </form>
      {inspected && inspected.id === attemptID.trim() && <RecordDetails opened={inspected} meters={meters} />}
    </Section>
    {canRead && scopeAllowed(scopes, 'aiplex:quota:simulate') && <Section title="Review a policy revision" description="Validate a draft against the active policy. The resulting artifact requires a coordinated deployment.">
      <div><Button disabled={busy} disabledReason={!planLoaded ? NO_POLICY : undefined} onClick={() => { if (policy) setDraft(JSON.stringify(policy.policy, null, 2)) }}>Start from active policy</Button></div>
      <Field label="Draft quota policy">{c => <textarea {...c} className={`${textareaClass} h-48`} value={draft} onChange={e => { setDraft(e.target.value); setArtifact(null) }} />}</Field>
      <div><Button disabled={busy} disabledReason={!policy ? NO_POLICY : !draft ? 'Enter or load a draft policy.' : undefined} onClick={() => void run(async () => setArtifact(await api.validateQuotaPolicy(api.safeQuotaJSON(draft), policy!.active.digest)))}>Validate policy artifact</Button></div>
      {artifact !== null && <Details value={artifact} />}
    </Section>}
    {canRead && scopeAllowed(scopes, 'aiplex:quota:loans') && <Section title="Share unused allocation" description="Loans follow configured lending rules and original budget windows. Repeated submissions reuse the operation ID. Inspect uncertain outcomes before starting another operation."
      actions={<Button variant="ghost" disabled={busy} onClick={() => void run(async () => { const nonce = crypto.randomUUID(); sessionStorage.setItem(`aiplex-quota-nonce:${operationOwner}`, nonce); setOperationNonce(nonce) })}>Start a new operation</Button>}>
      <Panel className="space-y-3">
        <div className="grid gap-3 sm:grid-cols-3">
          <Field label="Lending rule">{c => <select {...c} className={selectClass} value={loanRule} onChange={e => setLoanRule(e.target.value)}><option value="">Select a rule</option>{policy?.policy.sharing?.map(rule => <option key={rule.id}>{rule.id}</option>)}</select>}</Field>
          <Field label="Amount in policy units">{c => <input {...c} className={inputClass} value={loanAmount} onChange={e => setLoanAmount(e.target.value)} />}</Field>
          <Field label="Loan expiry">{c => <input {...c} className={inputClass} type="datetime-local" value={loanExpiry} onChange={e => setLoanExpiry(e.target.value)} />}</Field>
        </div>
        <Button disabled={busy} disabledReason={!policy ? NO_POLICY : !loanRule ? 'Select a lending rule.' : !loanAmount ? 'Enter an amount.' : !loanExpiry ? 'Enter an expiry.' : undefined} onClick={() => void run(async () => { const amount = Number(loanAmount); if (!/^[1-9]\d*$/.test(loanAmount) || !Number.isSafeInteger(amount) || amount <= 0) throw new Error('Enter a positive exact integer amount.'); const fields = { rule_id: loanRule, amount, expires_at: new Date(loanExpiry).toISOString() }; const id = await api.quotaOperationKey(operationScope, 'loan', fields); setDetail(await api.quotaMutation('/loans', { id, ...fields }, id)); setRevision(v => v + 1) })}>Grant policy-authorized loan</Button>
      </Panel>
      <div className="flex flex-wrap items-end gap-3">
        <Field label="Loan ID to return" className="w-72">{c => <input {...c} className={inputClass} value={returnID} onChange={e => setReturnID(e.target.value)} />}</Field>
        <Button disabled={busy} disabledReason={!policy ? NO_POLICY : !returnID ? 'Enter a loan ID.' : undefined} onClick={() => void run(async () => { setDetail(await api.quotaMutation(`/loans/${encodeURIComponent(returnID)}/return`, {}, await api.quotaOperationKey(operationScope, 'return-loan', returnID))); setRevision(v => v + 1) })}>Return unused amount</Button>
      </div>
    </Section>}
    {canRead && scopeAllowed(scopes, 'aiplex:quota:reconcile:plan') && <Section title="Plan a reconciliation" description="Use verified terminal raw counters. Original evidence and prices remain recorded; correcting one attempt does not reopen a quarantined binding.">
      <Panel className="space-y-3">
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Attempt">{c => <input {...c} className={inputClass} value={attemptID} onChange={e => setAttemptID(e.target.value)} />}</Field>
          <Field label="Evidence reference">{c => <input {...c} className={inputClass} value={evidence} onChange={e => setEvidence(e.target.value)} />}</Field>
          <Field label="Admitted model version" hint="The version the call was admitted for, also if another one answered.">{c => <input {...c} className={inputClass} value={version} onChange={e => setVersion(e.target.value)} />}</Field>
          <Field label="Provider resource ID">{c => <input {...c} className={inputClass} value={resourceID} onChange={e => setResourceID(e.target.value)} />}</Field>
          <Field label="Plan expiry">{c => <input {...c} className={inputClass} type="datetime-local" value={expires} onChange={e => setExpires(e.target.value)} />}</Field>
          <Field label="Reason">{c => <input {...c} className={inputClass} value={reason} onChange={e => setReason(e.target.value)} />}</Field>
        </div>
        <Field label="Raw usage by policy meter">{c => <textarea {...c} className={`${textareaClass} h-24`} value={usage} onChange={e => setUsage(e.target.value)} />}</Field>
        <Button disabled={busy} disabledReason={!policy ? NO_POLICY : !attemptID ? 'Enter an attempt.' : !evidence ? 'Enter an evidence reference.' : !reason ? 'Enter a reason.' : !expires ? 'Enter a plan expiry.' : undefined} onClick={() => void run(async () => { const fields = { attempt_id: attemptID, reason, evidence_ref: evidence, usage: api.safeQuotaJSON(usage), model_version: version, provider_resource_id: resourceID, expires_at: new Date(expires).toISOString() }; const id = await api.quotaOperationKey(operationScope, 'reconciliation-plan', fields); const plan = await api.quotaMutation<api.Reconciliation>('/reconciliations', { id, ...fields }, id); setPlanID(plan.id); setReview({ plan }); setConfirmation(''); setApplyStarted(false) })}>Create reconciliation plan</Button>
      </Panel>
    </Section>}
    {canRead && <Section title={canApprove ? 'Review and apply reconciliation' : 'Review reconciliation'}>
      <div className="flex flex-wrap items-end gap-3">
        <Field label="Reconciliation plan ID" className="w-72">{c => <input {...c} className={inputClass} value={planID} onChange={e => { setPlanID(e.target.value); setReview(null); setConfirmation('') }} />}</Field>
        <Button disabled={busy} disabledReason={!planID ? 'Enter a plan ID.' : undefined} onClick={() => void run(() => inspectPlan(planID))}>Load saved plan</Button>
      </div>
      {review && <>
        <Details value={review} />
      </>}
      {review && canApprove && <>
        <p className="text-sm text-fg">{review.plan.independent_approval ? 'A different authorized principal must approve this plan.' : 'Approval follows this deployment’s configured policy.'}</p>
        <Field label="Reviewed reconciliation digest" hint="Enter the digest shown above to confirm you reviewed this plan.">{c => <input {...c} className={`${inputClass} font-mono`} value={confirmation} onChange={e => setConfirmation(e.target.value)} />}</Field>
        <div><Button variant="primary" disabled={busy} disabledReason={applyReason} onClick={() => void run(async () => { setApplyStarted(true); try { await api.quotaMutation(`/reconciliations/${encodeURIComponent(review.plan.id)}/apply`, { digest: confirmation }, await api.quotaOperationKey(operationScope, 'reconciliation-apply', [review.plan.id, confirmation])); setReview(await api.quotaReconciliation(review.plan.id)); setRevision(v => v + 1) } catch (e) { try { setReview(await api.quotaReconciliation(review.plan.id)) } catch { /* Keep the reviewed plan; never automatically retry a write. */ } throw e } })}>Apply reviewed reconciliation</Button></div>
      </>}
    </Section>}
  </>
}
