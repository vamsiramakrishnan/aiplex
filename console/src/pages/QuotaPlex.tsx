import { useEffect, useState } from 'react'
import * as api from '../api/quota'
import { useAuth } from '../hooks/useAuth'
import ShortId from '../components/ShortId'
import { Button, Code, CodeBlock, EmptyState, Field, LoadError, Loading, Notice, Pager, Panel, Section, Stat, Table, Td, Th, Time, inputClass, selectClass, textareaClass } from '../components/ui'

function Details({ value }: { value: unknown }) { return <CodeBlock maxHeight="md">{JSON.stringify(value, null, 2)}</CodeBlock> }
const KINDS = ['budgets', 'loans', 'attempts', 'terminal-work', 'reconciliations', 'schedulers', 'scheduled-jobs', 'audit']
const KIND_LABEL: Record<string, string> = { budgets: 'Budgets', loans: 'Loans', attempts: 'Attempts', 'terminal-work': 'Terminal work', reconciliations: 'Reconciliations', schedulers: 'Schedulers', 'scheduled-jobs': 'Scheduled jobs', audit: 'Audit' }
const BUSY = 'Another operation is in progress.'
const NO_POLICY = 'The active policy has not loaded.'
export default function QuotaPlex() {
  const { user } = useAuth()
  const [operationNonce, setOperationNonce] = useState('initial')
  const [policy, setPolicy] = useState<api.QuotaPolicy | null>(null)
  const [kind, setKind] = useState('budgets')
  const [page, setPage] = useState<api.Inventory | null>(null)
  // The cursors of the pages visited, so the list can go back: the last one is the page shown.
  const [afters, setAfters] = useState<string[]>([''])
  const after = afters[afters.length - 1]
  const [detail, setDetail] = useState<unknown>(null)
  const [error, setError] = useState('')
  const [loadError, setLoadError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [revision, setRevision] = useState(0)
  const [attemptID, setAttemptID] = useState('')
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
    let active = true
    setPage(null); setLoadError(null)
    Promise.all([api.quotaPolicy(), api.quotaInventory(kind, after)]).then(([p, rows]) => {
      if (!active) return
      setPolicy(p); setPage(rows); setLoadError(null)
    }).catch(e => { if (active) setLoadError(String(e instanceof Error ? e.message : e)) })
    return () => { active = false }
  }, [kind, after, revision])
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
    {policy && <section aria-label="Active quota policy" className="space-y-3">
      <p className="text-sm text-muted">Active policy <Code>{`${policy.policy.id} · revision ${policy.policy.revision}`}</Code></p>
      <div className="grid gap-4 sm:grid-cols-3">
        <Stat label="Budget rules" value={policy.policy.budgets?.length ?? 0} />
        <Stat label="Rate rules" value={policy.policy.rates?.length ?? 0} />
        <Stat label="Concurrency rules" value={policy.policy.concurrency?.length ?? 0} />
      </div>
    </section>}
    <Section title="Records" description="Inspect what QuotaPlex holds for your tenant, one page at a time.">
      <div className="flex flex-wrap items-end gap-3">
        <Field label="Inventory" className="w-56">{c => <select {...c} className={selectClass} value={kind} onChange={e => { setKind(e.target.value); setAfters(['']) }}>{KINDS.map(k => <option key={k} value={k}>{KIND_LABEL[k] ?? k}</option>)}</select>}</Field>
        <Button disabled={busy} onClick={() => setRevision(v => v + 1)}>Reload</Button>
      </div>
      {!page ? (loadError !== null ? <LoadError what="quota inventory" error={loadError} onRetry={() => setRevision(v => v + 1)} /> : <Loading label="Loading quota inventory" />) : <>
        <p className="text-xs text-muted">As of <Time value={page.as_of} /></p>
        {page.records.length === 0 ? <EmptyState>No records in this page.</EmptyState> : <Table caption="Quota records">
          <thead><tr><Th>Record</Th></tr></thead>
          <tbody>{page.records.map(record => <tr key={record.id}>
            <Td mono><Button variant="link" aria-label={`Show details of ${record.id}`} title={record.id} onClick={() => { setDetail(record.value); if (kind === 'reconciliations') void run(() => inspectPlan(record.id)) }}><ShortId value={record.id} /></Button></Td>
          </tr>)}</tbody>
        </Table>}
        {(!page.done || afters.length > 1) && <Pager page={afters.length} hasPrevious={afters.length > 1} hasNext={!page.done} disabled={busy} onPrevious={() => setAfters(a => a.slice(0, -1))} onNext={() => setAfters(a => [...a, page.next_after_id ?? ''])} />}
      </>}
      {detail !== null && <Details value={detail} />}
    </Section>
    <Section title="Inspect an attempt" description="Unknown work retains its hold. A timeout does not establish zero usage.">
      <div className="flex flex-wrap items-end gap-3">
        <Field label="Attempt ID" className="w-72">{c => <input {...c} className={inputClass} value={attemptID} onChange={e => setAttemptID(e.target.value)} />}</Field>
        <Button disabled={busy} disabledReason={!attemptID ? 'Enter an attempt ID.' : undefined} onClick={() => void run(async () => setDetail(await api.quotaAttempt(attemptID)))}>Inspect attempt</Button>
      </div>
    </Section>
    <Section title="Review a policy revision" description="Validate a draft against the active policy. The resulting artifact requires a coordinated deployment.">
      <div><Button disabled={busy} disabledReason={!planLoaded ? NO_POLICY : undefined} onClick={() => { if (policy) setDraft(JSON.stringify(policy.policy, null, 2)) }}>Start from active policy</Button></div>
      <Field label="Draft quota policy">{c => <textarea {...c} className={`${textareaClass} h-48`} value={draft} onChange={e => { setDraft(e.target.value); setArtifact(null) }} />}</Field>
      <div><Button disabled={busy} disabledReason={!policy ? NO_POLICY : !draft ? 'Enter or load a draft policy.' : undefined} onClick={() => void run(async () => setArtifact(await api.validateQuotaPolicy(api.safeQuotaJSON(draft), policy!.active.digest)))}>Validate policy artifact</Button></div>
      {artifact !== null && <Details value={artifact} />}
    </Section>
    <Section title="Share unused allocation" description="Loans follow configured lending rules and original budget windows. Repeated submissions reuse the operation ID. Inspect uncertain outcomes before starting another operation."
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
    </Section>
    <Section title="Plan a reconciliation" description="Use verified terminal raw counters. Original evidence and prices remain recorded; correcting one attempt does not reopen a quarantined binding.">
      <Panel className="space-y-3">
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Attempt">{c => <input {...c} className={inputClass} value={attemptID} onChange={e => setAttemptID(e.target.value)} />}</Field>
          <Field label="Evidence reference">{c => <input {...c} className={inputClass} value={evidence} onChange={e => setEvidence(e.target.value)} />}</Field>
          <Field label="Observed model version">{c => <input {...c} className={inputClass} value={version} onChange={e => setVersion(e.target.value)} />}</Field>
          <Field label="Provider resource ID">{c => <input {...c} className={inputClass} value={resourceID} onChange={e => setResourceID(e.target.value)} />}</Field>
          <Field label="Plan expiry">{c => <input {...c} className={inputClass} type="datetime-local" value={expires} onChange={e => setExpires(e.target.value)} />}</Field>
          <Field label="Reason">{c => <input {...c} className={inputClass} value={reason} onChange={e => setReason(e.target.value)} />}</Field>
        </div>
        <Field label="Raw usage by policy meter">{c => <textarea {...c} className={`${textareaClass} h-24`} value={usage} onChange={e => setUsage(e.target.value)} />}</Field>
        <Button disabled={busy} disabledReason={!policy ? NO_POLICY : !attemptID ? 'Enter an attempt.' : !evidence ? 'Enter an evidence reference.' : !reason ? 'Enter a reason.' : !expires ? 'Enter a plan expiry.' : undefined} onClick={() => void run(async () => { const fields = { attempt_id: attemptID, reason, evidence_ref: evidence, usage: api.safeQuotaJSON(usage), model_version: version, provider_resource_id: resourceID, expires_at: new Date(expires).toISOString() }; const id = await api.quotaOperationKey(operationScope, 'reconciliation-plan', fields); const plan = await api.quotaMutation<api.Reconciliation>('/reconciliations', { id, ...fields }, id); setPlanID(plan.id); setReview({ plan }); setConfirmation(''); setApplyStarted(false) })}>Create reconciliation plan</Button>
      </Panel>
    </Section>
    <Section title="Review and apply reconciliation">
      <div className="flex flex-wrap items-end gap-3">
        <Field label="Reconciliation plan ID" className="w-72">{c => <input {...c} className={inputClass} value={planID} onChange={e => { setPlanID(e.target.value); setReview(null); setConfirmation('') }} />}</Field>
        <Button disabled={busy} disabledReason={!planID ? 'Enter a plan ID.' : undefined} onClick={() => void run(() => inspectPlan(planID))}>Load saved plan</Button>
      </div>
      {review && <>
        <Details value={review} />
        <p className="text-sm text-fg">{review.plan.independent_approval ? 'A different authorized principal must approve this plan.' : 'Approval follows this deployment’s configured policy.'}</p>
        <Field label="Reviewed reconciliation digest" hint="Enter the digest shown above to confirm you reviewed this plan.">{c => <input {...c} className={`${inputClass} font-mono`} value={confirmation} onChange={e => setConfirmation(e.target.value)} />}</Field>
        <div><Button variant="primary" disabled={busy} disabledReason={applyReason} onClick={() => void run(async () => { setApplyStarted(true); try { await api.quotaMutation(`/reconciliations/${encodeURIComponent(review.plan.id)}/apply`, { digest: confirmation }, await api.quotaOperationKey(operationScope, 'reconciliation-apply', [review.plan.id, confirmation])); setReview(await api.quotaReconciliation(review.plan.id)); setRevision(v => v + 1) } catch (e) { try { setReview(await api.quotaReconciliation(review.plan.id)) } catch { /* Keep the reviewed plan; never automatically retry a write. */ } throw e } })}>Apply reviewed reconciliation</Button></div>
      </>}
    </Section>
  </>
}
