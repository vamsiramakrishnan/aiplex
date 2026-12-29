import { Fragment, useEffect, useRef, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import * as api from '../api/usage'
import { describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import { importPriceCatalog, searchPriceCatalog, type PriceCatalogImportResponse } from '../api/integrations'
import { ErrorPanel } from '../components/UsageError'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import PriceSync, { describeMeters } from '../components/PriceSync'
import { useAccess } from '../hooks/useAccess'
import { Button, ConfirmAction, EmptyState, Field, Loading, Notice, Panel, Section, Table, Td, Th, Time, checkboxClass, inputClass, selectClass } from '../components/ui'

const muted = 'text-xs text-muted'
const LISTED_METERS = new Set<string>(api.ALL_PRICE_METERS)

export interface PriceDraft {
  id: string
  model_id: string
  provider: string
  currency: string
  scale: string
  meters: Record<api.PriceMeter, { numerator: string; denominator: string }>
  effective_from: string
  effective_until: string
  /** Selectors: '' matches any exchange. */
  batch: '' | 'true' | 'false'
  image_size: string
  image_quality: string
  /** Catalog provenance of an imported price; carried through edits so saving does not drop it. */
  source?: api.PriceSource
  /** Full stored price record so service_tier, tiers, unlisted meters, and unknown fields survive edits. */
  base?: api.ModelPrice
}

const blankMeters = () => Object.fromEntries(api.ALL_PRICE_METERS.map((m) => [m, { numerator: '', denominator: '' }])) as PriceDraft['meters']
export const blankDraft = (): PriceDraft => ({ id: '', model_id: '', provider: '', currency: 'USD', scale: '6', meters: blankMeters(), effective_from: '', effective_until: '', batch: '', image_size: '', image_quality: '' })

export function draftFromPrice(price: api.ModelPrice): PriceDraft {
  const meters = blankMeters()
  for (const name of api.ALL_PRICE_METERS) {
    const rate = price.meters[name]
    if (rate) meters[name] = { numerator: String(rate.numerator), denominator: String(rate.denominator) }
  }
  return {
    id: price.id,
    model_id: price.model_id,
    provider: price.provider ?? '',
    currency: price.currency,
    scale: String(price.scale),
    meters,
    effective_from: price.effective_from ?? '',
    effective_until: price.effective_until ?? '',
    batch: price.batch === undefined ? '' : price.batch ? 'true' : 'false',
    image_size: price.image_size ?? '',
    image_quality: price.image_quality ?? '',
    ...(price.source ? { source: price.source } : {}),
    base: { ...price, meters: { ...price.meters } },
  }
}

const safeInt = (text: string, min: number) => /^\d+$/.test(text) && Number.isSafeInteger(Number(text)) && Number(text) >= min

/** Validates a draft with the backend's rules; returns the merged record over stored fields or every problem found. */
export function priceFromDraft(draft: PriceDraft, stored?: api.ModelPrice): { price?: api.ModelPrice; errors: string[] } {
  const errors: string[] = []
  const id = draft.id.trim()
  if (!id || id.length > 512) errors.push('Price ID is required (up to 512 characters).')
  if (!draft.model_id.trim()) errors.push('Model ID is required.')
  if (!/^[A-Z]{3}$/.test(draft.currency)) errors.push('Currency must be three capital letters, e.g. USD.')
  if (!/^\d+$/.test(draft.scale) || Number(draft.scale) > 18) errors.push('Scale must be a whole number from 0 to 18.')

  const base = stored ?? draft.base
  const meters: Record<string, api.PriceRate> = {}
  if (base?.meters) {
    for (const [k, v] of Object.entries(base.meters)) {
      if (!LISTED_METERS.has(k) && v) {
        meters[k] = v
      }
    }
  }
  for (const name of api.ALL_PRICE_METERS) {
    const { numerator, denominator } = draft.meters[name]
    if (!numerator.trim() && !denominator.trim()) continue
    if (!safeInt(numerator.trim(), 0) || !safeInt(denominator.trim(), 1)) errors.push(`${name}: numerator must be a whole number ≥ 0 and denominator a whole number ≥ 1.`)
    else meters[name] = { numerator: Number(numerator), denominator: Number(denominator) }
  }
  if (Object.keys(meters).length === 0 && !errors.some((e) => e.includes(': numerator'))) errors.push('Price at least one meter.')
  const from = draft.effective_from.trim(), until = draft.effective_until.trim()
  for (const [label, value] of [['Effective from', from], ['Effective until', until]] as const) if (value && Number.isNaN(Date.parse(value))) errors.push(`${label} must be an RFC 3339 timestamp, e.g. 2026-11-01T00:00:00Z.`)
  if (from && until && Date.parse(until) <= Date.parse(from)) errors.push('Effective until must be after effective from.')
  if (errors.length) return { errors }

  const merged: api.ModelPrice = {
    ...(base ? { ...base } : {}),
    id,
    model_id: draft.model_id.trim(),
    currency: draft.currency,
    scale: Number(draft.scale),
    meters: meters as api.ModelPrice['meters'],
  }
  if (draft.provider.trim()) merged.provider = draft.provider.trim()
  else delete merged.provider
  if (from) merged.effective_from = from
  else delete merged.effective_from
  if (until) merged.effective_until = until
  else delete merged.effective_until
  if (draft.batch) merged.batch = draft.batch === 'true'
  else delete merged.batch
  if (draft.image_size.trim()) merged.image_size = draft.image_size.trim()
  else delete merged.image_size
  if (draft.image_quality.trim()) merged.image_quality = draft.image_quality.trim()
  else delete merged.image_quality
  if (draft.source) merged.source = draft.source
  else if (!base?.source) delete merged.source
  if (merged.source === undefined) delete merged.source

  return { errors, price: merged }
}

const describeSelectors = (p: api.ModelPrice) => [
  p.batch === undefined ? '' : `batch ${p.batch ? 'only' : 'excluded'}`,
  p.service_tier ? `tier ${p.service_tier}` : '',
  p.tiers?.length ? `${p.tiers.length} context tier(s)` : '',
  p.image_size ? `size ${p.image_size}` : '',
  p.image_quality ? `quality ${p.image_quality}` : '',
].filter(Boolean).join(', ') || 'any'

type Editing = { mode: 'create' } | { mode: 'edit'; revision: number; stored: api.ModelPrice }

export default function UsagePrices() {
  const access = useAccess()
  const formRef = useRef<HTMLFormElement>(null)
  const client = useQueryClient()
  const query = useQuery({ queryKey: ['usage-prices'], queryFn: api.listPrices })
  const [editing, setEditing] = useState<Editing | null>(null)
  const [draft, setDraft] = useState<PriceDraft>(blankDraft)
  const [problems, setProblems] = useState<string[]>([])
  const [message, setMessage] = useState('')
  const [conflictError, setConflictError] = useState<unknown>(null)
  const conflict = conflictError !== null
  const [busy, setBusy] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState<api.PriceResource | null>(null)
  const [catalogOpen, setCatalogOpen] = useState(false)
  const [catalogQ, setCatalogQ] = useState('')
  const [catalogSource, setCatalogSource] = useState('litellm')
  const [selectedIDs, setSelectedIDs] = useState<string[]>([])
  const [acceptPartial, setAcceptPartial] = useState(true)
  const [replaceExisting, setReplaceExisting] = useState(false)
  const [importRes, setImportRes] = useState<PriceCatalogImportResponse | null>(null)
  const [syncOpen, setSyncOpen] = useState(false)

  const catalogQuery = useQuery({
    queryKey: ['price-catalog', catalogSource, catalogQ],
    queryFn: () => searchPriceCatalog({ q: catalogQ, source: catalogSource, limit: 25 }),
    enabled: catalogOpen,
    retry: false,
  })
  const importMut = useMutation({
    mutationFn: (dryRun: boolean) => importPriceCatalog({
      source: catalogSource,
      ids: selectedIDs,
      accept_partial: acceptPartial,
      replace: replaceExisting,
      dry_run: dryRun,
    }),
    onSuccess: async (res) => {
      setImportRes(res)
      if (!res.dry_run) {
        await client.invalidateQueries({ queryKey: ['usage-prices'] })
      }
    },
    onError: (err) => setMessage(describeApiError(err).summary),
  })

  // The form sits below the table; bring it into view and put the cursor in its first field.
  const editKey = editing ? `${editing.mode}:${editing.mode === 'edit' ? editing.revision : ''}` : ''
  useEffect(() => {
    if (!editKey) return
    formRef.current?.scrollIntoView?.({ block: 'center' })
    formRef.current?.querySelector<HTMLInputElement>('input:not([readonly])')?.focus()
  }, [editKey])

  const open = (next: Editing, value: PriceDraft) => { setEditing(next); setDraft(value); setProblems([]); setMessage(''); setConflictError(null); setConfirmDelete(null) }
  const close = () => { setEditing(null); setProblems([]); setMessage(''); setConflictError(null) }

  // A failed write never changes local state: the server decides whether the revision was current.
  function failure(e: unknown) {
    if (isRevisionConflict(e) || isRevisionRequired(e)) { setConflictError(e); setMessage('') }
    else setMessage(describeApiError(e).summary)
  }

  async function save(e: FormEvent) {
    e.preventDefault()
    if (!editing || busy) return
    const { price, errors } = priceFromDraft(draft, editing.mode === 'edit' ? editing.stored : undefined)
    setProblems(errors)
    if (!price) return
    setBusy(true); setMessage(''); setConflictError(null)
    try {
      await api.putPrice(price, editing.mode === 'edit' ? editing.revision : 0)
      await client.invalidateQueries({ queryKey: ['usage-prices'] })
      close()
    } catch (err) { failure(err) } finally { setBusy(false) }
  }

  async function loadLatest() {
    if (!editing) return
    setBusy(true)
    try {
      const latest = await api.getPrice(draft.id.trim())
      await client.invalidateQueries({ queryKey: ['usage-prices'] })
      open({ mode: 'edit', revision: latest.revision, stored: latest.spec }, draftFromPrice(latest.spec))
      setMessage(`Loaded revision ${latest.revision}. Re-apply your changes and save.`)
    } catch (err) {
      if (api.errorStatus(err) === 404) { await client.invalidateQueries({ queryKey: ['usage-prices'] }); open({ mode: 'create' }, draft); setMessage('This price was deleted by someone else. Saving will create it again.') }
      else failure(err)
    } finally { setBusy(false) }
  }

  async function remove(price: api.PriceResource) {
    if (busy) return
    setBusy(true); setMessage(''); setConflictError(null)
    try {
      await api.deletePrice(price.id, price.revision)
      setConfirmDelete(null)
      await client.invalidateQueries({ queryKey: ['usage-prices'] })
    } catch (err) {
      failure(err)
      if (isRevisionConflict(err) || isRevisionRequired(err)) { setConfirmDelete(null); await client.invalidateQueries({ queryKey: ['usage-prices'] }) }
    } finally { setBusy(false) }
  }

  const setMeter = (name: api.PriceMeter, part: 'numerator' | 'denominator', value: string) => setDraft((d) => ({ ...d, meters: { ...d.meters, [name]: { ...d.meters[name], [part]: value } } }))
  const text = (name: 'id' | 'model_id' | 'provider' | 'currency' | 'scale' | 'effective_from' | 'effective_until' | 'image_size' | 'image_quality') => ({ value: draft[name], onChange: (e: { target: { value: string } }) => setDraft((d) => ({ ...d, [name]: e.target.value })) })

  const meterInputs = (m: api.PriceMeter) => <div key={m} className="grid grid-cols-2 gap-3">
    <Field label={`${m} numerator`}>{(c) => <input {...c} className={inputClass} inputMode="numeric" value={draft.meters[m].numerator} onChange={(e) => setMeter(m, 'numerator', e.target.value)} />}</Field>
    <Field label={`${m} denominator`}>{(c) => <input {...c} className={inputClass} inputMode="numeric" value={draft.meters[m].denominator} onChange={(e) => setMeter(m, 'denominator', e.target.value)} />}</Field>
  </div>

  const textField = (label: string, name: 'id' | 'model_id' | 'provider' | 'currency' | 'scale' | 'effective_from' | 'effective_until' | 'image_size' | 'image_quality', extra?: { placeholder?: string; readOnly?: boolean; maxLength?: number; inputMode?: 'numeric' }) =>
    <Field label={label}>{(c) => <input {...c} className={inputClass} {...text(name)} {...extra} />}</Field>

  const adminReason = access.reason('admin')
  const catalogEntries = catalogQuery.data?.entries ?? []
  const storedExtra = editing?.mode === 'edit' ? editing.stored : draft.base
  const preservedUnlistedMeters = storedExtra?.meters ? Object.keys(storedExtra.meters).filter((k) => !LISTED_METERS.has(k)) : []
  const preservedNotes = [
    storedExtra?.service_tier ? `service_tier=${storedExtra.service_tier}` : '',
    storedExtra?.tiers?.length ? `${storedExtra.tiers.length} tier override(s)` : '',
    preservedUnlistedMeters.length ? `extra meters: ${preservedUnlistedMeters.join(', ')}` : '',
  ].filter(Boolean)

  return <Section id="model-prices" title="Model prices"
    description="Prices are matched to each exchange by model, provider and selectors; cost stays unknown for records no price covers. Changes are checked by optimistic concurrency against the stored revision."
    actions={<div className="flex flex-wrap gap-2">
      <Button disabledReason={adminReason} aria-expanded={syncOpen} onClick={() => setSyncOpen((o) => !o)}>{syncOpen ? 'Hide Google Cloud sync' : 'Sync from Google Cloud'}</Button>
      <Button disabledReason={adminReason} onClick={() => { setCatalogOpen((o) => !o); setImportRes(null) }}>{catalogOpen ? 'Hide catalog import' : 'Import catalog'}</Button>
      <Button disabledReason={adminReason} onClick={() => open({ mode: 'create' }, blankDraft())}>Add price</Button>
    </div>}>
    {syncOpen && !adminReason && <PriceSync />}
    {catalogOpen && (
      <div role="group" aria-label="Bundled price catalog" className="mb-4">
        <Panel className="space-y-4">
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Catalog source">{(c) => <select {...c} className={selectClass} value={catalogSource} onChange={(e) => { setCatalogSource(e.target.value); setSelectedIDs([]) }}>
              <option value="litellm">LiteLLM snapshot</option>
              <option value="models.dev">models.dev snapshot</option>
            </select>}</Field>
            <Field label="Search model or provider">{(c) => <input {...c} type="search" className={inputClass} value={catalogQ} onChange={(e) => setCatalogQ(e.target.value)} placeholder="claude-sonnet, gpt-4o, gemini-2.5…" />}</Field>
          </div>
          <div className="flex flex-wrap gap-x-6 gap-y-2 text-sm text-muted">
            <label className="inline-flex items-center gap-2"><input type="checkbox" className={checkboxClass} checked={acceptPartial} onChange={(e) => setAcceptPartial(e.target.checked)} /> Accept partial conversions (import supported meters)</label>
            <label className="inline-flex items-center gap-2"><input type="checkbox" className={checkboxClass} checked={replaceExisting} onChange={(e) => setReplaceExisting(e.target.checked)} /> Overwrite existing price IDs</label>
          </div>
          {catalogQuery.isPending ? (
            <Loading label="Searching bundled catalog…" />
          ) : catalogQuery.isError ? (
            <ErrorPanel error={catalogQuery.error} what="price catalog" onRetry={() => void catalogQuery.refetch()} />
          ) : catalogEntries.length === 0 ? (
            <EmptyState>No catalog entries match this search. Try a shorter model or provider name.</EmptyState>
          ) : (
            <Table className="max-h-60 overflow-y-auto" caption="Catalog prices">
              <thead>
                <tr>
                  <Th className="sticky top-0"><span className="sr-only">Select</span></Th>
                  <Th className="sticky top-0">Provider / model</Th>
                  <Th align="right" className="sticky top-0">Input / 1M</Th>
                  <Th align="right" className="sticky top-0">Output / 1M</Th>
                  <Th align="right" className="sticky top-0">Cache read / 1M</Th>
                </tr>
              </thead>
              <tbody>
                {catalogEntries.map((entry) => {
                  const cid = `${entry.provider}/${entry.model}`
                  const checked = selectedIDs.includes(cid)
                  return (
                    <tr key={cid}>
                      <Td><input type="checkbox" className={checkboxClass} aria-label={`Select ${cid}`} checked={checked} onChange={() => setSelectedIDs((prev) => checked ? prev.filter((x) => x !== cid) : [...prev, cid])} /></Td>
                      <Td mono>{cid}</Td>
                      <Td numeric>{entry.input_per_mtok ? `$${entry.input_per_mtok}` : '—'}</Td>
                      <Td numeric>{entry.output_per_mtok ? `$${entry.output_per_mtok}` : '—'}</Td>
                      <Td numeric>{entry.cache_read_per_mtok ? `$${entry.cache_read_per_mtok}` : '—'}</Td>
                    </tr>
                  )
                })}
              </tbody>
            </Table>
          )}
          <div className="flex flex-wrap items-center gap-2">
            <Button disabledReason={adminReason} disabled={selectedIDs.length === 0 || importMut.isPending} onClick={() => importMut.mutate(true)}>Dry run ({selectedIDs.length})</Button>
            <Button disabledReason={adminReason} disabled={selectedIDs.length === 0 || importMut.isPending} onClick={() => importMut.mutate(false)}>
              {importMut.isPending ? 'Importing…' : `Import selected (${selectedIDs.length})`}
            </Button>
            {selectedIDs.length === 0 && <span className={muted}>Select at least one catalog entry to import.</span>}
          </div>
          {importRes && (
            <div role="status" className="space-y-1 rounded-md border border-line bg-surface p-3 text-sm">
              <p className="font-medium">{importRes.dry_run ? 'Dry run preview:' : 'Import complete:'} {importRes.imported} price(s) processed from {importRes.source}.</p>
              {importRes.results.map((r) => (
                <p key={r.catalog_id} className="font-mono text-xs">{r.catalog_id} → {r.action}{r.price_id ? ` (${r.price_id})` : ''}{r.error ? ` — ${r.error}` : ''}</p>
              ))}
            </div>
          )}
        </Panel>
      </div>
    )}
    {message && <Notice tone="denied" role="alert">{message}</Notice>}
    {conflict && (editing?.mode === 'edit' ? (
      <RevisionConflictNotice error={conflictError} onReload={() => void loadLatest()} loading={busy} resource={`price ${draft.id}`} />
    ) : (
      <Notice tone="warning" role="alert">
        <p>Nothing was saved; a price with this ID already exists or changed.</p>
        <p className="mt-1">The list below has been refreshed.</p>
      </Notice>
    ))}

    {query.isPending ? <Loading label="Loading prices…" />
      : query.isError ? <ErrorPanel error={query.error} what="model prices" onRetry={() => void query.refetch()} />
      : query.data.length === 0 ? <EmptyState>No prices configured. Cost is unknown until a price is configured or quota settles it.</EmptyState>
      : <Table caption="Configured model prices">
        <thead><tr><Th>ID</Th><Th>Model</Th><Th>Provider</Th><Th>Currency / scale</Th><Th title="Rates in minor units per quantity">Meters</Th><Th>Selectors</Th><Th>Effective</Th><Th align="right">Revision</Th><Th><span className="sr-only">Actions</span></Th></tr></thead>
        <tbody>{query.data.map((p) => <Fragment key={p.id}>
          <tr>
            <Th rowHeader>{p.id}</Th>
            <Td>{p.spec.model_id}{p.spec.source && <div className={muted}>imported from {p.spec.source.catalog}{p.spec.source.retrieved_at ? <>, snapshot <Time value={p.spec.source.retrieved_at} /></> : ''}: list price, can be stale</div>}</Td>
            <Td>{p.spec.provider || '—'}</Td>
            <Td>{p.spec.currency} / {p.spec.scale}</Td><Td mono wrap>{describeMeters(p.spec)}</Td>
            <Td className="text-xs">{describeSelectors(p.spec)}</Td>
            <Td className="text-xs">{p.spec.effective_from || p.spec.effective_until ? <>{p.spec.effective_from ? <Time value={p.spec.effective_from} /> : '…'} → {p.spec.effective_until ? <Time value={p.spec.effective_until} /> : '…'}</> : 'always'}</Td>
            <Td numeric>{p.revision}</Td>
            <Td className="whitespace-nowrap"><span className="inline-flex items-center gap-2"><Button size="sm" disabledReason={adminReason} aria-label={`Edit price ${p.id}`} onClick={() => open({ mode: 'edit', revision: p.revision, stored: p.spec }, draftFromPrice(p.spec))}>Edit</Button><Button variant="danger" size="sm" disabledReason={adminReason} aria-label={`Delete price ${p.id}`} data-delete-price={p.id} onClick={() => { setConfirmDelete(p); setMessage(''); setConflictError(null) }}>Delete</Button></span></Td>
          </tr>
          {confirmDelete?.id === p.id && <ConfirmAction
            colSpan={9}
            message={<>Delete price <strong>{p.id}</strong>? Cost stays unknown for requests that only this price covered, unless QuotaPlex settles it. This cannot be undone.</>}
            pending={busy}
            pendingLabel="Deleting…"
            onConfirm={() => void remove(p)}
            onCancel={() => { setConfirmDelete(null); setTimeout(() => document.querySelector<HTMLElement>(`[data-delete-price="${p.id}"]`)?.focus(), 0) }}
          />}
        </Fragment>)}</tbody>
      </Table>}

    {editing && <form ref={formRef} aria-label={editing.mode === 'create' ? 'Add price' : `Edit price ${draft.id}`} onSubmit={(e) => void save(e)}>
      <Panel className="space-y-4">
        <Section as="div" level={3} title={editing.mode === 'create' ? 'Add price' : `Edit price (revision ${editing.revision})`} />
        {preservedNotes.length > 0 && (
          <p className={muted}>Preserved fields kept on save: {preservedNotes.join(' · ')}</p>
        )}
        {problems.length > 0 && <Notice tone="denied" role="alert"><ul className="list-disc pl-5">{problems.map((p) => <li key={p}>{p}</li>)}</ul></Notice>}
        <div className="grid gap-4 sm:grid-cols-3">
          {textField('Price ID', 'id', { readOnly: editing.mode === 'edit' })}
          {textField('Model ID', 'model_id')}
          {textField('Provider (optional)', 'provider')}
          {textField('Currency', 'currency', { maxLength: 3 })}
          {textField('Scale (decimal places of the minor unit)', 'scale', { inputMode: 'numeric' })}
        </div>
        <fieldset className="space-y-2"><legend className="text-sm font-medium text-fg">Token and request meters</legend><p className={muted}>Rate = numerator minor units (at the scale above) per denominator raw units. A numerator of 0 declares a meter free; leave both blank if it is not priced.</p>
          <div className="grid gap-3 sm:grid-cols-2">{api.PRICE_METERS.map(meterInputs)}</div>
        </fieldset>
        <fieldset className="space-y-2"><legend className="text-sm font-medium text-fg">Modality token meters</legend><p className={muted}>Audio, image, video and text splits are part of the input or output tokens. A split you price here is charged at its own rate and taken out of the parent total, so it is not counted twice. If a modality is priced and cache reads or writes are priced too, a record whose cache counters are unknown cannot be priced.</p>
          <div className="grid gap-3 sm:grid-cols-2">{api.MODALITY_METERS.map(meterInputs)}</div>
        </fieldset>
        <fieldset className="space-y-2"><legend className="text-sm font-medium text-fg">Unit meters</legend><p className={muted}>Milliseconds of audio, voice session or video, and the count of generated images. These are separate quantities, never tokens: a rate of 1 per 1000 on a milliseconds meter means 1 minor unit per second.</p>
          <div className="grid gap-3 sm:grid-cols-2">{api.UNIT_METERS.map(meterInputs)}</div>
        </fieldset>
        <fieldset className="space-y-2"><legend className="text-sm font-medium text-fg">Selectors (optional)</legend><p className={muted}>Narrow the price to some exchanges. A price without a selector matches any value; when several prices match, the one with the most selectors wins, and an exact tie prices nothing.</p>
          <div className="grid gap-4 sm:grid-cols-3">
            <Field label="Batch">{(c) => <select {...c} className={selectClass} value={draft.batch} onChange={(e) => setDraft((d) => ({ ...d, batch: e.target.value as PriceDraft['batch'] }))}><option value="">Any exchange</option><option value="true">Batch exchanges only</option><option value="false">Non-batch exchanges only</option></select>}</Field>
            {textField('Image size', 'image_size', { placeholder: '1024x1024' })}
            {textField('Image quality', 'image_quality', { placeholder: 'high' })}
          </div>
        </fieldset>
        <div className="grid gap-4 sm:grid-cols-2">{textField('Effective from (RFC 3339, optional)', 'effective_from', { placeholder: '2026-11-01T00:00:00Z' })}{textField('Effective until (RFC 3339, optional)', 'effective_until', { placeholder: '2027-01-01T00:00:00Z' })}</div>
        <div className="flex gap-3"><Button type="submit" variant="primary" disabled={busy}>Save price</Button><Button onClick={close}>Cancel</Button></div>
      </Panel>
    </form>}
  </Section>
}
