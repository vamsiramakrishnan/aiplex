import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import * as api from '../api/modelSurfaces'
import { formatCount } from '../api/usage'
import { ADMIN_REASON, useAccess } from '../hooks/useAccess'
import { ErrorNotice } from './Forbidden'
import { EmptyState, Field, Loading, Notice, Pager, Section, StatusBadge, Table, Td, Th, Time, selectClass } from './ui'

const DAY_MS = 24 * 60 * 60 * 1000

type StateFilter = 'open' | 'settled' | ''
type AgeFilter = '' | '1d' | '7d'
const AGE_MS: Record<Exclude<AgeFilter, ''>, number> = { '1d': DAY_MS, '7d': 7 * DAY_MS }

/** How long ago an ISO time was, in whole units ("3 days"), or undefined when it has no usable time. */
export function ageText(iso: string | undefined, now: number = Date.now()): string | undefined {
  const t = iso ? Date.parse(iso) : NaN
  if (Number.isNaN(t)) return undefined
  const ms = Math.max(0, now - t)
  const days = Math.floor(ms / DAY_MS)
  if (days >= 1) return `${days} ${days === 1 ? 'day' : 'days'}`
  const hours = Math.floor(ms / 3_600_000)
  if (hours >= 1) return `${hours} ${hours === 1 ? 'hour' : 'hours'}`
  return `${Math.floor(ms / 60_000)} min`
}
/** An open batch created more than a day ago: its results were probably never fetched. */
export const isStaleOpen = (b: Pick<api.ModelBatch, 'state' | 'created_at'>, now: number = Date.now()): boolean => {
  const t = b.created_at ? Date.parse(b.created_at) : NaN
  return b.state === 'open' && !Number.isNaN(t) && now - t > DAY_MS
}

/** Provider batch jobs created through the gateway, newest first. */
export default function OpenBatches() {
  const access = useAccess()
  if (!access.isAdmin) return <Notice tone="denied" role="alert">{ADMIN_REASON}</Notice>
  return <BatchList />
}

function BatchList() {
  const [state, setState] = useState<StateFilter>('open')
  const [order, setOrder] = useState<'newest' | 'id'>('newest')
  const [age, setAge] = useState<AgeFilter>('')
  // The cutoff is resolved when the choice changes so the query key stays stable between renders.
  const [olderThan, setOlderThan] = useState<string | undefined>(undefined)
  const [cursors, setCursors] = useState<string[]>([''])
  const cursor = cursors[cursors.length - 1]
  const q = useQuery({ queryKey: ['model-batches', state, order, olderThan ?? '', cursor], queryFn: () => api.listBatches({ state: state || undefined, order, older_than: olderThan, cursor, limit: 50 }), retry: false })
  const reset = () => setCursors([''])
  const now = Date.now()
  const staleCount = q.data ? q.data.batches.filter(b => isStaleOpen(b, now)).length : 0
  return <Section title={state === 'open' ? 'Open batches' : state === 'settled' ? 'Settled batches' : 'All batches'} description="Provider batch jobs created through AIPlex, newest first by default. An open batch holds quota exposure and a concurrency slot until its results are fetched through AIPlex. Until then its usage and cost stay unknown.">
    {staleCount > 0 && <Notice tone="warning" role="note">{staleCount === 1 ? '1 open batch has' : `${staleCount} open batches have`} been open for more than a day and {staleCount === 1 ? 'is' : 'are'} marked: the results were probably never fetched.</Notice>}
    <div className="flex flex-wrap gap-4">
      <Field label="Show" className="w-64">{(c) => <select {...c} className={selectClass} value={state} onChange={e => { setState(e.target.value as StateFilter); reset() }}><option value="open">Open (awaiting results)</option><option value="settled">Settled</option><option value="">All</option></select>}</Field>
      <Field label="Order" className="w-64">{(c) => <select {...c} className={selectClass} value={order} onChange={e => { setOrder(e.target.value as 'newest' | 'id'); reset() }}><option value="newest">Newest first</option><option value="id">By record ID</option></select>}</Field>
      <Field label="Created" className="w-64">{(c) => <select {...c} className={selectClass} value={age} onChange={e => { const v = e.target.value as AgeFilter; setAge(v); setOlderThan(v ? new Date(Date.now() - AGE_MS[v]).toISOString() : undefined); reset() }}><option value="">Any time</option><option value="1d">More than a day ago</option><option value="7d">More than 7 days ago</option></select>}</Field>
    </div>
    {q.isPending ? <Loading label="Loading batches" />
      : q.isError ? <ErrorNotice error={q.error} need="admin" what="batches" onRetry={() => void q.refetch()} />
      : q.data.batches.length === 0 ? <EmptyState>{q.data.next_cursor ? 'No batches on this page; choose Next to see more.' : cursors.length > 1 ? 'No more batches.' : age ? 'No batches match. Batches without a creation time are left out of an age filter.' : state === 'open' ? 'No open batches. Nothing is holding quota for a batch.' : 'No batches match.'}</EmptyState>
      : <Table caption="Provider batches">
        <thead><tr>{['Surface', 'Provider', 'Batch', 'Created', 'Settled', 'Quota attempt', 'Model', 'State', 'Provider status'].map(h => <Th key={h}>{h}</Th>)}<Th align="right">Items</Th></tr></thead>
        <tbody>{q.data.batches.map(b => {
          const stale = isStaleOpen(b, now)
          return <tr key={b.id} className={'border-b border-line last:border-b-0'} data-stale={stale ? 'true' : undefined}>
            <Th rowHeader>{b.surface_id}</Th><Td>{b.provider}</Td><Td mono wrap>{b.batch_id}</Td>
            <Td className="whitespace-nowrap"><Time value={b.created_at} />{stale && <span className="ml-2"><StatusBadge status={`open for ${ageText(b.created_at, now)}`} tone="warning" /></span>}</Td>
            <Td className="whitespace-nowrap">{b.state === 'open' ? 'not yet' : <Time value={b.settled_at} />}</Td>
            <Td mono wrap>{b.attempt_id || '—'}</Td><Td>{b.model || '—'}</Td>
            <Td><StatusBadge status={b.state === 'open' ? 'open' : 'settled'} /></Td>
            <Td>{b.provider_status || api.UNKNOWN}{b.ended && ' (ended)'}</Td>
            <Td numeric>{b.expected === null || b.expected === undefined ? api.UNKNOWN : formatCount(b.expected)}</Td>
          </tr>
        })}</tbody>
      </Table>}
    {q.data && (
      <Pager
        page={cursors.length}
        hasPrevious={cursors.length > 1}
        hasNext={!!q.data.next_cursor}
        onPrevious={() => setCursors(c => c.slice(0, -1))}
        onNext={() => setCursors(c => [...c, q.data!.next_cursor!])}
        disabled={q.isFetching}
      />
    )}
  </Section>
}
