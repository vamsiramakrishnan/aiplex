import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import * as billing from '../api/billing'
import { listAccessPoints } from '../api/accessPoints'
import type { ModelPrice } from '../api/usage'
import { ErrorPanel } from './UsageError'
import { Button, Code, DescriptionList, EmptyState, Field, Loading, Notice, Panel, ReloadButton, Section, StatusBadge, Table, Td, Th, Time, checkboxClass, selectClass, type Tone } from './ui'

const muted = 'text-xs text-muted'

/** Meters as "name numerator/denominator", the way the price table shows them. */
export const describeMeters = (p: Pick<ModelPrice, 'meters'>) =>
  Object.entries(p.meters ?? {}).filter(([, v]) => v).map(([m, rate]) => `${m} ${rate!.numerator}/${rate!.denominator}`).join(', ')

const priceText = (p: ModelPrice | null | undefined) => (p ? `${p.currency} at scale ${p.scale}: ${describeMeters(p) || 'no meters'}` : 'none')

const IDENTITY_LABEL: Record<string, string> = { workload: 'workload identity', adc: 'application default credentials', unavailable: 'unavailable' }

const PLAN_STATUS: Record<string, { label: string; tone: Tone }> = {
  new: { label: 'new', tone: 'ok' },
  changed: { label: 'changed', tone: 'warning' },
  unchanged: { label: 'unchanged', tone: 'unknown' },
  kept_manual: { label: 'kept manual', tone: 'unknown' },
}
const MAPPING_TONE: Record<string, Tone> = { accepted: 'ok', proposed: 'warning', rejected: 'denied', ignored: 'unknown' }

const NOT_CONFIGURED: Record<billing.BillingNeed, string> = {
  prices: 'Google Cloud price sync is not configured on the server: the billing account is not set',
  reconcile: 'Billing reconciliation is not configured on the server: the Cloud Billing export table is not set',
}

/**
 * Where the server's billing settings stand. Each screen needs only its own setting: price sync the billing account,
 * reconciliation the export table. Stops the flow when that setting is absent.
 */
export function BillingConfigStatus({ config, need }: { config: billing.BillingConfig; need: billing.BillingNeed }) {
  if (!billing.canRun(config, need)) {
    return <Notice tone="warning" role="alert">
      <p className="font-medium">{NOT_CONFIGURED[need]} ({billing.settingFor(need)}).</p>
      <p className="mt-1">Missing settings: {config.missing.length ? config.missing.join(', ') : 'unknown (the server did not name them)'}.</p>
      <p className="mt-1">Set {billing.settingFor(need)} on every replica of the API and restart it. The server calls Google with its own identity (workload identity or application default credentials), so no key goes in configuration.</p>
    </Notice>
  }
  return <div className="space-y-3">
    <DescriptionList items={[
      { term: 'Billing account', detail: config.billing_account ? <Code nowrap>{config.billing_account}</Code> : need === 'prices' ? 'not set' : 'not set (needed only for price sync)' },
      { term: 'Service', detail: config.service ? <Code nowrap>{config.service}</Code> : 'not set' },
      { term: 'Export table', detail: config.export_table ? <Code>{config.export_table}</Code> : need === 'reconcile' ? 'not set' : 'not set (needed only to reconcile with billing)' },
      { term: 'Google identity', detail: IDENTITY_LABEL[config.identity] ?? config.identity },
    ]} />
    {config.identity === 'unavailable' && <Notice tone="warning" role="note">The server has no Google identity, so calls to Google will be refused. Run the API with workload identity or application default credentials.</Notice>}
  </div>
}

function PricePlanSection() {
  const client = useQueryClient()
  const [replace, setReplace] = useState(false)
  const [selected, setSelected] = useState<string[]>([])
  const [stale, setStale] = useState(false)
  const [applied, setApplied] = useState<billing.PriceApplyResult | null>(null)
  // apply sends the replace flag the plan was made with, whatever the checkbox says now.
  const plan = useMutation({
    mutationFn: () => billing.planPrices(replace),
    onMutate: () => { setSelected([]); setStale(false); setApplied(null) },
  })
  const apply = useMutation({
    mutationFn: ({ digest, models, replace }: { digest: string; models: string[]; replace: boolean }) => billing.applyPrices(digest, models, replace),
    onMutate: () => { setStale(false); setApplied(null) },
    onSuccess: async (res) => {
      setApplied(res)
      setSelected([])
      plan.reset()
      await client.invalidateQueries({ queryKey: ['usage-prices'] })
    },
    onError: (err) => { if (billing.isPricePlanStale(err)) setStale(true) },
  })
  const data = plan.data
  const applicableModels = [...new Set((data?.prices ?? []).filter(billing.applicable).map((r) => r.model))]
  const toggle = (model: string) => setSelected((s) => (s.includes(model) ? s.filter((m) => m !== model) : [...s, model]))
  const unchanged = applied?.unchanged ?? []

  return <Section level={3} title="Prices from Google Cloud"
    description="Check prices reads the Cloud Billing Pricing API with the server's identity and converts the SKUs of accepted mapping entries. It writes nothing; only the rows you select are applied.">
    <div className="flex flex-wrap items-center gap-x-6 gap-y-3">
      <label className="inline-flex items-center gap-2 text-sm text-muted"><input type="checkbox" className={checkboxClass} checked={replace} onChange={(e) => setReplace(e.target.checked)} /> Replace prices set by hand</label>
      <Button disabled={plan.isPending || apply.isPending} onClick={() => plan.mutate()}>{plan.isPending ? 'Checking prices…' : data ? 'Check prices again' : 'Check prices'}</Button>
    </div>
    {plan.isError && <ErrorPanel error={plan.error} what="the Google Cloud prices" />}
    {stale && <Notice tone="warning" role="alert">
      <p className="font-medium">Nothing was applied: the plan is out of date.</p>
      <p className="mt-1">The Google Cloud prices, the SKU mapping or the saved prices changed after this check. Check prices again and review the new plan.</p>
      <div className="mt-2"><Button size="sm" disabled={plan.isPending} onClick={() => plan.mutate()}>Check prices again</Button></div>
    </Notice>}
    {apply.isError && !stale && <ErrorPanel error={apply.error} what="the selected prices" />}
    {applied && <Notice tone={applied.refused.length ? 'warning' : 'ok'} role="status">
      <p>Applied {applied.applied.length} price(s){applied.applied.length ? ': ' + applied.applied.map((a) => `${a.model} as ${a.price_id} (revision ${String(a.revision)})`).join(', ') : ''}.{unchanged.length ? ` Already matched: ${unchanged.join(', ')}.` : ''}</p>
      {applied.refused.length > 0 && <><p className="mt-1">Refused:</p><ul className="list-disc pl-5">{applied.refused.map((r, i) => <li key={`${r.model}-${r.price_id ?? ''}-${i}`}>{r.model}{r.price_id ? ` (${r.price_id})` : ''}: {r.reason}</li>)}</ul></>}
    </Notice>}
    {data && <div className="space-y-4">
      <p className={muted}>Fetched <Time value={data.fetched_at} />. Plan <Code nowrap>{data.plan_digest}</Code>, {data.replace ? 'replacing prices set by hand' : 'keeping prices set by hand'}.</p>
      {replace !== data.replace && <Notice tone="warning" role="note">Replace prices set by hand changed after this check. Applying uses the plan as checked; check prices again to use the new setting.</Notice>}
      {data.warnings.length > 0 && <Notice tone="warning" role="note"><ul className="list-disc pl-5">{data.warnings.map((w) => <li key={w}>{w}</li>)}</ul></Notice>}
      {data.prices.length === 0
        ? <EmptyState>No accepted mapping entry produced a price. Accept SKU mapping entries below, then check prices again.</EmptyState>
        : <Table caption="Price plan">
          <thead><tr><Th><span className="sr-only">Select</span></Th><Th>Model</Th><Th>Price ID</Th><Th>Status</Th><Th>Current</Th><Th>Proposed</Th><Th>SKUs</Th></tr></thead>
          <tbody>{data.prices.map((row, i) => {
            const status = PLAN_STATUS[row.status] ?? { label: row.status, tone: 'unknown' as Tone }
            const can = billing.applicable(row)
            return <tr key={`${row.model}-${row.price_id}-${i}`}>
              <Td>{can
                ? <input type="checkbox" className={checkboxClass} aria-label={`Select ${row.model}`} checked={selected.includes(row.model)} onChange={() => toggle(row.model)} />
                : <span className="sr-only">{row.status === 'kept_manual' ? 'Kept; see the status for why.' : 'Nothing to apply.'}</span>}</Td>
              <Td mono>{row.model}</Td>
              <Td mono>{row.price_id || 'none'}</Td>
              <Td><StatusBadge status={status.label} tone={status.tone} />{row.detail && <p className="mt-1 text-xs text-muted">{row.detail}</p>}</Td>
              <Td mono wrap>{priceText(row.current)}</Td>
              <Td mono wrap>{priceText(row.proposed)}</Td>
              <Td mono wrap>{row.skus.join(', ') || 'none'}</Td>
            </tr>
          })}</tbody>
        </Table>}
      {data.prices.some((r) => r.status === 'kept_manual') && <p className={muted}>A kept manual row is left as it is; its status says why. A price set by hand with the same id is replaced only when you check with Replace prices set by hand.</p>}
      <div className="flex flex-wrap items-center gap-3">
        <Button variant="primary"
          disabled={apply.isPending}
          disabledReason={applicableModels.length === 0 ? 'No row is new or changed.' : selected.length === 0 ? 'Select at least one new or changed row first.' : undefined}
          onClick={() => apply.mutate({ digest: data.plan_digest, models: selected, replace: data.replace })}>{apply.isPending ? 'Applying…' : `Apply selected (${selected.length})`}</Button>
        {applicableModels.length > 0 && <Button variant="ghost" onClick={() => setSelected(selected.length === applicableModels.length ? [] : applicableModels)}>{selected.length === applicableModels.length ? 'Clear selection' : 'Select all new and changed'}</Button>}
      </div>
      {data.unpriced.length > 0 && <Section level={4} title={`Unpriced models (${data.unpriced.length})`} description="Models the Google Cloud prices do not cover. Their cost stays unknown until a price is set.">
        <Table caption="Unpriced models"><thead><tr><Th>Model</Th><Th>Status</Th><Th>Reason</Th></tr></thead>
          <tbody>{data.unpriced.map((u, i) => <tr key={`${u.model}-${i}`}><Td mono>{u.model}</Td><Td>{u.status || 'unknown'}</Td><Td>{u.reason}</Td></tr>)}</tbody></Table>
      </Section>}
      {data.skipped.length > 0 && <Section level={4} title={`Skipped SKUs (${data.skipped.length})`} description="SKUs that were not converted, and why.">
        <Table caption="Skipped SKUs"><thead><tr><Th>SKU</Th><Th>Status</Th><Th>Reason</Th></tr></thead>
          <tbody>{data.skipped.map((s, i) => <tr key={`${s.sku}-${i}`}><Td mono>{s.sku}</Td><Td>{s.status || 'unknown'}</Td><Td>{s.reason}</Td></tr>)}</tbody></Table>
      </Section>}
    </div>}
  </Section>
}

type Decision = 'accept' | 'reject' | undefined

function MappingEntries({ entries, caption, decide }: { entries: billing.MappingEntry[]; caption: string; decide?: { decisions: Record<string, Decision>; set: (sku: string, d: Decision) => void } }) {
  return <Table caption={caption}>
    <thead><tr><Th>SKU</Th><Th>Description</Th><Th>Model</Th><Th>Provider</Th><Th>Meter</Th><Th>Batch</Th><Th>{decide ? 'Decision' : 'Status'}</Th><Th>Note</Th>{decide && <Th><span className="sr-only">Actions</span></Th>}</tr></thead>
    <tbody>{entries.map((e, i) => {
      const d = decide?.decisions[e.sku_id]
      return <tr key={`${e.sku_id}-${i}`}>
        <Td mono>{e.sku_id}</Td>
        <Td>{e.sku_description || 'none'}</Td>
        <Td mono>{e.model || 'none'}</Td>
        <Td>{e.provider || 'any'}</Td>
        <Td mono>{e.meter || 'none'}</Td>
        <Td>{e.batch ? 'batch only' : 'any'}</Td>
        <Td>{decide
          ? <StatusBadge status={d === 'accept' ? 'accepted' : d === 'reject' ? 'rejected' : 'not decided'} tone={d === 'accept' ? 'ok' : d === 'reject' ? 'denied' : 'unknown'} />
          : <StatusBadge status={e.status} tone={MAPPING_TONE[e.status] ?? 'unknown'} />}</Td>
        <Td className="text-xs">{e.note || ''}</Td>
        {decide && <Td className="whitespace-nowrap"><span className="inline-flex items-center gap-2">
          <Button size="sm" aria-pressed={d === 'accept'} aria-label={`Accept ${e.sku_id}`} onClick={() => decide.set(e.sku_id, d === 'accept' ? undefined : 'accept')}>Accept</Button>
          <Button size="sm" aria-pressed={d === 'reject'} aria-label={`Reject ${e.sku_id}`} onClick={() => decide.set(e.sku_id, d === 'reject' ? undefined : 'reject')}>Reject</Button>
        </span></Td>}
      </tr>
    })}</tbody>
  </Table>
}

const entryWord = (n: number) => `entr${n === 1 ? 'y' : 'ies'}`

function MappingDraft({ mapping, onSaved, onReload, reloading }: { mapping: billing.PriceMapping; onSaved: (saved: billing.PriceMapping, accepted: number, rejected: number) => void; onReload: () => void; reloading: boolean }) {
  const [accessPoint, setAccessPoint] = useState('')
  const [model, setModel] = useState('')
  const [decisions, setDecisions] = useState<Record<string, Decision>>({})
  const [conflict, setConflict] = useState(false)
  const aps = useQuery({ queryKey: ['access-points'], queryFn: listAccessPoints, retry: false })
  const models = [...new Set((aps.data?.find((a) => a.id === accessPoint)?.spec.models ?? []).map((m) => m.name).filter(Boolean))]
  const draft = useMutation({
    mutationFn: () => billing.draftPriceMapping(accessPoint, model),
    onMutate: () => { setDecisions({}); setConflict(false) },
  })
  const proposed = draft.data?.proposed ?? []
  const accepted = proposed.filter((e) => decisions[e.sku_id] === 'accept')
  const rejected = proposed.filter((e) => decisions[e.sku_id] === 'reject')
  const decided = accepted.length + rejected.length
  const save = useMutation({
    mutationFn: () => billing.putPriceMapping(billing.mappingWithDecisions(mapping.mapping, accepted, rejected), mapping.digest),
    onMutate: () => setConflict(false),
    onSuccess: (saved) => { onSaved(saved, accepted.length, rejected.length); draft.reset(); setDecisions({}) },
    onError: (err) => { if (billing.isPriceMappingConflict(err)) setConflict(true) },
  })
  const undecided = proposed.length - decided
  const draftReason = !accessPoint ? 'Choose an access point first.' : !model ? 'Choose a model first.' : undefined

  return <div role="group" aria-label="Draft mapping entries with a model" className="space-y-4">
    <form aria-label="Draft mapping entries" onSubmit={(e) => { e.preventDefault(); if (!draftReason) draft.mutate() }}>
      <Panel className="space-y-4">
        <p className={muted}>The model is asked, through the access point, which model and meter each unmapped SKU is. Nothing is saved until you decide: accepted entries are priced, rejected entries are saved as rejected so they are never priced or drafted again, and undecided entries are not saved.</p>
        {aps.isError && <ErrorPanel error={aps.error} what="access points" onRetry={() => void aps.refetch()} />}
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Access point">{(c) => <select {...c} className={selectClass} value={accessPoint} disabled={aps.isPending} onChange={(e) => { setAccessPoint(e.target.value); setModel('') }}>
            <option value="">{aps.isPending ? 'Loading access points…' : 'Choose an access point'}</option>
            {(aps.data ?? []).map((a) => <option key={a.id} value={a.id}>{a.spec.display_name ? `${a.spec.display_name} (${a.id})` : a.id}</option>)}
          </select>}</Field>
          <Field label="Model" hint={accessPoint && models.length === 0 ? 'This access point exposes no models.' : undefined}>{(c) => <select {...c} className={selectClass} value={model} disabled={!accessPoint || models.length === 0} onChange={(e) => setModel(e.target.value)}>
            <option value="">Choose a model</option>
            {models.map((m) => <option key={m} value={m}>{m}</option>)}
          </select>}</Field>
        </div>
        <div className="flex flex-wrap items-center gap-3">
          <Button type="submit" disabled={draft.isPending} disabledReason={draftReason}>{draft.isPending ? 'Drafting…' : 'Draft entries'}</Button>
        </div>
      </Panel>
    </form>
    {draft.isError && <ErrorPanel error={draft.error} what="the drafted mapping entries" />}
    {draft.data && <div className="space-y-3">
      {draft.data.warnings.length > 0 && <Notice tone="warning" role="note"><ul className="list-disc pl-5">{draft.data.warnings.map((w) => <li key={w}>{w}</li>)}</ul></Notice>}
      {proposed.length === 0
        ? <EmptyState>The model proposed no entries. Every SKU may already be in the mapping, or the model could not match any.</EmptyState>
        : <>
          <MappingEntries caption="Drafted mapping entries" entries={proposed} decide={{ decisions, set: (sku, d) => setDecisions((all) => ({ ...all, [sku]: d })) }} />
          <p className={muted}>{accepted.length} accepted, {rejected.length} rejected, {undecided} not decided. Entries you do not decide on are not saved.</p>
          {conflict && <Notice tone="warning" role="alert">
            <p className="font-medium">Nothing was saved: the SKU mapping changed after it was loaded.</p>
            <p className="mt-1">Your decisions are kept. Reload the latest version, review it, and save again.</p>
            <div className="mt-2"><Button size="sm" disabled={reloading} onClick={() => { setConflict(false); onReload() }}>Reload latest version</Button></div>
          </Notice>}
          {save.isError && !conflict && <ErrorPanel error={save.error} what="the SKU mapping" />}
          <Button variant="primary" disabled={save.isPending || reloading} disabledReason={decided === 0 ? 'Accept or reject at least one drafted entry first.' : undefined} onClick={() => save.mutate()}>{save.isPending ? 'Saving…' : `Save decisions (${decided})`}</Button>
        </>}
    </div>}
  </div>
}

function MappingSection() {
  const client = useQueryClient()
  const query = useQuery({ queryKey: ['billing-price-mapping'], queryFn: billing.getPriceMapping, retry: false })
  const [drafting, setDrafting] = useState(false)
  const [saved, setSaved] = useState('')
  const entries = query.data?.mapping.entries ?? []
  return <Section level={3} title="SKU mapping"
    description="Which Google Cloud SKU is which model and meter. Only accepted entries are converted into prices; proposed, ignored and rejected entries never are."
    actions={<>
      <ReloadButton fetching={query.isFetching} onClick={() => void query.refetch()} />
      <Button aria-expanded={drafting} disabled={!query.data} onClick={() => { setDrafting((d) => !d); setSaved('') }}>{drafting ? 'Hide drafting' : 'Draft with a model'}</Button>
    </>}>
    {saved && <Notice tone="ok" role="status">{saved}</Notice>}
    {query.isPending ? <Loading label="Loading the SKU mapping…" />
      : query.isError ? <ErrorPanel error={query.error} what="the SKU mapping" onRetry={() => void query.refetch()} />
      : <>
        {entries.length === 0
          ? <EmptyState>The mapping has no entries. Draft entries with a model and accept the right ones, then check prices.</EmptyState>
          : <MappingEntries caption="SKU mapping entries" entries={entries} />}
        <p className={muted}>Revision {String(query.data.revision)}, digest <Code nowrap>{query.data.digest || 'none'}</Code>.</p>
        {drafting && <MappingDraft mapping={query.data} reloading={query.isFetching}
          onReload={() => void query.refetch()}
          onSaved={(next, nAccepted, nRejected) => { client.setQueryData(['billing-price-mapping'], next); setSaved(`Saved ${[nAccepted ? `${nAccepted} accepted` : '', nRejected ? `${nRejected} rejected` : ''].filter(Boolean).join(' and ')} ${entryWord(nAccepted + nRejected)} (revision ${String(next.revision)}). Check prices to see what they change.`); setDrafting(false) }} />}
      </>}
  </Section>
}

/** The "Sync from Google Cloud" flow on the prices page. Admin only: the parent opens it only for an administrator. */
export default function PriceSync() {
  const config = useQuery({ queryKey: ['billing-config'], queryFn: billing.getBillingConfig, retry: false })
  return <div role="group" aria-label="Sync from Google Cloud" className="mb-4">
    <Panel className="space-y-6">
      {config.isPending ? <Loading label="Loading the billing settings…" />
        : config.isError ? <ErrorPanel error={config.error} what="the billing settings" onRetry={() => void config.refetch()} />
        : <>
          <BillingConfigStatus config={config.data} need="prices" />
          {billing.canRun(config.data, 'prices') && <>
            <PricePlanSection />
            <MappingSection />
          </>}
        </>}
    </Panel>
  </div>
}
