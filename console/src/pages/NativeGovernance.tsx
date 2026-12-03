import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Button, Code, CodeBlock, DescriptionList, EmptyState, Field, Loading, Notice, Panel, Section, StatusBadge, Table, Td, Th, inputClass, selectClass } from '../components/ui'
import { listNativeProviders, listNativeBindings, readNativeBinding, planNativeBinding, getNativePlan, applyNativePlan, getNativeReceipt, type NativePlan, type NativeReceipt, type NativeObservation } from '../api/governance'


// This panel executes only operations from a saved, revisioned binding. Public
// provider metadata describes configuration; it is never enforcement evidence.
export default function NativeGovernance() {
  const providers = useQuery({ queryKey: ['native-providers'], queryFn: listNativeProviders, retry: false })
  const bindings = useQuery({ queryKey: ['native-bindings'], queryFn: listNativeBindings, retry: false })
  const [bindingId, setBindingId] = useState('')
  const [readIndex, setReadIndex] = useState('')
  const [desiredId, setDesiredId] = useState('')
  const [planId, setPlanId] = useState('')
  const [plan, setPlan] = useState<NativePlan | null>(null)
  const [observation, setObservation] = useState<NativeObservation | null>(null)
  const [receipt, setReceipt] = useState<NativeReceipt | null>(null)
  const [approval, setApproval] = useState('')
  const [busy, setBusy] = useState(false)
  const [attempted, setAttempted] = useState(false)
  const [error, setError] = useState('')
  const [now, setNow] = useState(Date.now())
  const binding = bindings.data?.find((record) => record.id === bindingId)
  const provider = providers.data?.find((entry) => entry.id === binding?.spec.driver_ref)
  const reads = binding?.spec.allowed.filter((grant) => provider?.operations.some((op) => op.name === grant.operation && !op.mutating && !op.credential)) ?? []
  const desired = binding?.spec.desired?.filter((entry) => provider?.operations.some((op) => op.name === entry.operation.name && op.mutating && !op.credential)) ?? []
  const reviewed = desired.find((entry) => entry.id === plan?.desired_id)
  const currentPlan = plan && binding && plan.binding_id === binding.id && plan.binding_revision === binding.revision && plan.driver_ref === binding.spec.driver_ref
  const expired = !!plan && (!Number.isFinite(Date.parse(plan.expires_at)) || Date.parse(plan.expires_at) <= now)

  useEffect(() => { const timer = setInterval(() => setNow(Date.now()), 1000); return () => clearInterval(timer) }, [])
  useEffect(() => { setPlan(null); setReceipt(null); setObservation(null); setApproval(''); setError(''); setReadIndex(''); setDesiredId(''); setAttempted(false) }, [bindingId, binding?.revision])

  async function action(work: () => Promise<void>) { setBusy(true); setError(''); try { await work() } catch (failure) { setError(failure instanceof Error ? failure.message : 'Native action failed.') } finally { setBusy(false) } }
  const discoveryError = providers.error ?? bindings.error
  const applyReason = !plan ? undefined
    : attempted ? 'Apply was already attempted for this plan. Inspect the receipt instead.'
    : receipt ? 'This plan already has a receipt. Inspect it instead of applying again.'
    : !provider?.apply_enabled ? 'Native apply is disabled by the operator for this provider.'
    : !currentPlan ? 'The binding changed. Review a new plan.'
    : expired ? 'The plan expired. Create and review a current plan.'
    : approval !== plan.digest ? 'Enter the plan digest to approve this plan.'
    : undefined
  return <Section
    title="Native agent governance"
    description="Inspect cloud resources and review saved desired actions. Registration and successful API calls do not prove that cloud enforcement or runtime readiness is active."
  >
    {discoveryError && <Notice tone="denied" role="alert">Native governance unavailable: {discoveryError.message}</Notice>}
    {(providers.isLoading || bindings.isLoading) && <Loading label="Loading configured providers and saved bindings" />}
    {providers.data && providers.data.length === 0 && <EmptyState>No native governance providers are configured for this tenant.</EmptyState>}
    {!!providers.data?.length && <Table caption="Native governance providers">
      <thead><tr><Th>Provider</Th><Th>Type</Th><Th>Status</Th><Th>Apply</Th></tr></thead>
      <tbody>{providers.data.map((entry) => <tr key={entry.id}>
        <Td mono>{entry.id}</Td><Td>{entry.type}</Td><Td><StatusBadge status={entry.status} /></Td><Td>{entry.apply_enabled ? 'Enabled by operator' : 'Disabled by operator'}</Td>
      </tr>)}</tbody>
    </Table>}
    <Field label="Saved agent binding">
      {(c) => <select {...c} value={bindingId} disabled={busy} onChange={(e) => setBindingId(e.target.value)} className={selectClass}><option value="">Choose a saved binding</option>{bindings.data?.map((record) => <option key={record.id} value={record.id}>{record.id} · revision {record.revision}</option>)}</select>}
    </Field>
    {bindings.isSuccess && bindings.data.length === 0 && <EmptyState>No saved bindings. Register a tenant-scoped binding through the API or SDK before reading or planning cloud actions.</EmptyState>}
    {binding && <>
      <DescriptionList items={[
        { term: 'Native agent', detail: binding.spec.agent.immutable_id },
        ...(binding.spec.delegated_user ? [{ term: 'Delegated user', detail: binding.spec.delegated_user.immutable_id }] : []),
        ...(binding.spec.registry ? [
          { term: 'Registry resource', detail: binding.spec.registry.native_resource_name },
          { term: 'Discovery URN', detail: binding.spec.registry.discovery_urn || 'Not recorded' },
        ] : []),
      ]} />
      {!provider && <Notice tone="warning" role="alert">This binding's provider is unavailable to the current session.</Notice>}
      <Panel className="space-y-3">
        <Section level={3} title="Observe native state">
          <Field label="Allowed read operation">
            {(c) => <select {...c} value={readIndex} onChange={(e) => setReadIndex(e.target.value)} disabled={busy} className={selectClass}><option value="">Choose an allowed read</option>{reads.map((entry, index) => <option key={`${entry.operation}:${entry.resource}`} value={index}>{entry.operation} · {entry.resource}</option>)}</select>}
          </Field>
        </Section>
        <Button disabled={busy} disabledReason={!busy && (readIndex === '' || !reads[Number(readIndex)]) ? 'Choose an allowed read operation first.' : undefined} onClick={() => void action(async () => { const read = reads[Number(readIndex)]; setObservation(await readNativeBinding(binding.id, binding.revision, { name: read.operation, resource: read.resource })) })}>Read native resource</Button>
        {observation && <div className="space-y-2">
          <p className="text-sm">Observed {new Date(observation.observed_at).toLocaleString()}</p>
          {observation.etag && <p className="break-all text-sm">Observation token: <Code>{observation.etag}</Code></p>}
          <CodeBlock>{JSON.stringify(observation.body ?? { result_digest: observation.result_digest }, null, 2)}</CodeBlock>
        </div>}
      </Panel>
      <Panel className="space-y-3">
        <Section level={3} title="Review a saved desired action">
          <Field label="Desired action">
            {(c) => <select {...c} value={desiredId} onChange={(e) => setDesiredId(e.target.value)} disabled={busy} className={selectClass}><option value="">Choose a saved desired action</option>{desired.map((entry) => <option key={entry.id} value={entry.id}>{entry.id} · {entry.operation.name}</option>)}</select>}
          </Field>
        </Section>
        <Button disabled={busy} disabledReason={!busy && !desiredId ? 'Choose a saved desired action first.' : undefined} onClick={() => void action(async () => { const saved = await planNativeBinding(binding.id, binding.revision, desiredId); setPlan(saved); setPlanId(saved.id); setApproval(''); setReceipt(null); setAttempted(false) })}>Create review plan</Button>
        <Field label="Saved plan ID">
          {(c) => <div className="flex gap-2">
            <input {...c} className={inputClass + ' min-w-0 flex-1 font-mono text-xs'} value={planId} disabled={busy} onChange={(e) => setPlanId(e.target.value)} placeholder="Load an existing saved plan" />
            <Button disabled={busy} disabledReason={!busy && !planId.trim() ? 'Enter a saved plan ID first.' : undefined} onClick={() => void action(async () => { const saved = await getNativePlan(planId.trim()); if (saved.binding_id !== binding.id || saved.binding_revision !== binding.revision) throw new Error('This plan does not match the selected binding revision.'); setPlan(saved); setApproval(''); setAttempted(false); setReceipt(null) })}>Load saved plan</Button>
          </div>}
        </Field>
      </Panel>
      {plan && <Panel className="space-y-3">
        <Section level={3} title="Saved plan review">
          <div className="space-y-3">
            <DescriptionList items={[
              { term: 'Operation', detail: <span className="break-all">{plan.operation} · {plan.resource}</span> },
              { term: 'Revisions', detail: `Binding revision ${plan.binding_revision} · Plan revision ${plan.revision}` },
              { term: 'Expiry', detail: expired ? 'Plan expired. Create and review a current plan.' : `Expires ${new Date(plan.expires_at).toLocaleString()}` },
              { term: 'Digest', detail: <Code>{plan.digest}</Code> },
              { term: 'Payload hash', detail: <Code>{plan.payload_hash}</Code> },
            ]} />
            {reviewed && <CodeBlock>{JSON.stringify(reviewed.operation, null, 2)}</CodeBlock>}
            {!currentPlan && <Notice tone="warning" role="alert">The binding changed. Review a new plan.</Notice>}
            <Field label="To approve this exact saved plan, enter its digest">
              {(c) => <input {...c} className={inputClass + ' font-mono text-xs'} value={approval} disabled={busy || attempted} onChange={(e) => setApproval(e.target.value)} autoComplete="off" />}
            </Field>
            <div className="flex flex-wrap gap-2">
              <Button variant="primary" disabled={busy} disabledReason={!busy ? applyReason : undefined} onClick={() => void action(async () => { setAttempted(true); try { setReceipt(await applyNativePlan(plan, approval)) } catch (failure) { try { setReceipt(await getNativeReceipt(plan.id)) } catch { /* outcome remains explicitly unknown */ }; throw failure } })}>Apply reviewed plan</Button>
              <Button disabled={busy} onClick={() => void action(async () => { setReceipt(await getNativeReceipt(plan.id)) })}>Inspect receipt</Button>
            </div>
            {!provider?.apply_enabled && <p className="text-sm text-muted">Native apply is disabled by the operator for this provider.</p>}
            {attempted && !receipt && <p role="status" className="text-sm">Outcome not confirmed. Inspect the saved receipt before taking another action; this panel will not retry apply.</p>}
            {receipt && <p role="status" className="text-sm">Native API outcome: <strong>{receipt.state}</strong>. Runtime readiness: <strong>{receipt.readiness || 'unverified'}</strong>. {receipt.state === 'pending' || receipt.state === 'unknown' ? 'Inspect the provider outcome; do not repeat the action.' : ''}</p>}
          </div>
        </Section>
      </Panel>}
    </>}
    {error && <Notice tone="denied" role="alert">{error}</Notice>}
  </Section>
}
