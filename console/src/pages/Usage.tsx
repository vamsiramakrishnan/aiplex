import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useLocation } from 'react-router-dom'
import * as api from '../api/usage'
import { RequestExplanation } from '../components/RequestExplanation'
import UsagePrices from './UsagePrices'
import { useAccess } from '../hooks/useAccess'
import { ErrorPanel } from '../components/UsageError'
import { CountCell } from '../components/OverviewUsageCells'
import { tokenUnreportedNote } from '../components/UsageSummaryTable'
import { UsageTruncationNotice } from '../components/UsageTruncationNotice'
import { useFocusTrap } from '../hooks/useFocusTrap'
import ShortId from '../components/ShortId'
import { Badge, Button, CodeBlock, FilterBar, TimeRangeField, CopyButton, DescriptionList, EmptyState, Field, Loading, Notice, Page, PageHeader, Pager, Panel, Section, Stat, StatusBadge, Table, TextLink, Td, Th, Time, checkboxClass, inputClass, selectClass } from '../components/ui'

const muted = 'text-xs text-muted'


export const GROUP_LABELS: Record<string, string> = {
  plane: 'Plane', provider: 'Provider', model_id: 'Model', tool_name: 'Tool', actor_id: 'Agent', principal_id: 'Principal', client_id: 'Client', access_point_id: 'Access point', caller_kind: 'Caller kind', status: 'Status', source: 'Source', error_class: 'Error class', policy_id: 'Policy', policy_rule: 'Policy rule', usage_bound: 'Usage bound', batch: 'Batch', hook_decision: 'Hooks', harness: 'Harness',
}
/** Heading for a group field; a tag is shown as "Tag key". */
export const groupName = (f: string): string => GROUP_LABELS[f] ?? (f.startsWith('tag:') ? `Tag ${f.slice(4)}` : f)

// ---- filters -------------------------------------------------------------

export interface FilterDraft {
  preset: api.TimePreset
  plane: string
  model_id: string
  tool_name: string
  actor_id: string
  principal_id: string
  client_id: string
  access_point_id: string
  caller_kind: string
  status: string
  source: string
  error_class: string
  policy_id: string
  policy_rule: string
  usage_bound: string
  batch: string
  harness: string
}
export const emptyDraft: FilterDraft = { preset: '24h', plane: '', model_id: '', tool_name: '', actor_id: '', principal_id: '', client_id: '', access_point_id: '', caller_kind: '', status: '', source: '', error_class: '', policy_id: '', policy_rule: '', usage_bound: '', batch: '', harness: '' }

const STATUSES = ['ok', 'error', 'denied', 'unknown']
/** The filter a link asks for: /usage?status=denied&since=24h. Only known values are taken; anything else is ignored. */
export function draftFromQuery(search: string): FilterDraft {
  const q = new URLSearchParams(search)
  const status = q.get('status') ?? ''
  const since = q.get('since') ?? ''
  return {
    ...emptyDraft,
    status: STATUSES.includes(status) ? status : '',
    preset: api.TIME_PRESETS.find((p) => p.id === since)?.id ?? emptyDraft.preset,
    policy_id: q.get('policy_id')?.trim() ?? '',
    policy_rule: q.get('policy_rule')?.trim() ?? '',
  }
}

/** Turns the form into API filters; the time window is resolved once, at apply time. */
export function buildFilter(draft: FilterDraft, now: Date = new Date()): api.UsageFilter {
  const filter: api.UsageFilter = { since: api.presetSince(draft.preset, now) }
  for (const name of ['plane', 'model_id', 'tool_name', 'actor_id', 'principal_id', 'client_id', 'access_point_id', 'caller_kind', 'status', 'source', 'error_class', 'policy_id', 'policy_rule', 'usage_bound', 'batch', 'harness'] as const) {
    const value = draft[name].trim()
    if (value) filter[name] = value
  }
  return filter
}

/** Filters kept behind "More filters"; the six most used stay visible. */
export const MORE_FILTERS = ['actor_id', 'principal_id', 'client_id', 'caller_kind', 'source', 'error_class', 'policy_id', 'policy_rule', 'usage_bound', 'batch', 'harness'] as const
/** How many of the less common filters hold a value. */
export const activeMoreFilters = (draft: FilterDraft): number => MORE_FILTERS.filter((n) => draft[n].trim() !== '').length

function UsageFilters({ draft, onChange, onApply }: { draft: FilterDraft; onChange: (next: FilterDraft) => void; onApply: () => void }) {
  const set = (name: keyof FilterDraft) => (e: { target: { value: string } }) => onChange({ ...draft, [name]: e.target.value })
  const [expanded, setExpanded] = useState(false)
  const active = activeMoreFilters(draft)
  // Collapsed filters that hold a value are still applied; the count stays on the toggle.
  const grid = 'grid gap-4 sm:grid-cols-2 lg:grid-cols-3'
  const more = (
    <Button variant="link" aria-expanded={expanded} aria-controls="usage-more-filters" onClick={() => setExpanded(!expanded)}>
      {expanded ? 'Fewer filters' : 'More filters'}{active > 0 ? ` (${active} active)` : ''}
    </Button>
  )
  return <FilterBar label="Usage filters" onApply={onApply} onReset={() => onChange(emptyDraft)} actions={more}>
        <TimeRangeField value={draft.preset} onChange={(preset) => onChange({ ...draft, preset })} />
        <Field label="Plane">{(c) => <select {...c} className={selectClass} value={draft.plane} onChange={set('plane')}><option value="">All planes</option><option value="llmplex">LLMPlex (models)</option><option value="mcplex">MCPlex (tools)</option><option value="skillsplex">SkillsPlex (skills)</option><option value="a2aplex">A2APlex (agents)</option><option value="memplex">MemPlex (memory)</option></select>}</Field>
        <Field label="Status">{(c) => <select {...c} className={selectClass} value={draft.status} onChange={set('status')}><option value="">Any status</option><option value="ok">ok</option><option value="error">error</option><option value="denied">denied</option><option value="unknown">unknown</option></select>}</Field>
        <Field label="Model">{(c) => <input {...c} className={inputClass} value={draft.model_id} onChange={set('model_id')} placeholder="e.g. gemini-2.5-flash" />}</Field>
        <Field label="Tool">{(c) => <input {...c} className={inputClass} value={draft.tool_name} onChange={set('tool_name')} placeholder="e.g. search_curriculum" />}</Field>
        <Field label="Access point">{(c) => <input {...c} className={inputClass} value={draft.access_point_id} onChange={set('access_point_id')} placeholder="access point ID" />}</Field>
      {expanded && <div id="usage-more-filters" role="group" aria-label="More filters" className={grid + ' col-span-full'}>
        <Field label="Agent">{(c) => <input {...c} className={inputClass} value={draft.actor_id} onChange={set('actor_id')} placeholder="agent / actor ID" />}</Field>
        <Field label="Principal">{(c) => <input {...c} className={inputClass} value={draft.principal_id} onChange={set('principal_id')} placeholder="user / principal ID" />}</Field>
        <Field label="Client">{(c) => <input {...c} className={inputClass} value={draft.client_id} onChange={set('client_id')} placeholder="client ID" />}</Field>
        <Field label="Caller kind">{(c) => <select {...c} className={selectClass} value={draft.caller_kind} onChange={set('caller_kind')}><option value="">Any caller kind</option><option value="agent">agent</option><option value="user">user</option><option value="client">client</option></select>}</Field>
        <Field label="Source">{(c) => <select {...c} className={selectClass} value={draft.source} onChange={set('source')}><option value="">Any source</option><option value="managed">managed (through AIPlex)</option><option value="reported">reported (by the client’s own telemetry)</option></select>}</Field>
        <Field label="Error class">{(c) => <input {...c} className={inputClass} value={draft.error_class} onChange={set('error_class')} placeholder="e.g. rate_limited" />}</Field>
        <Field label="Policy">{(c) => <input {...c} className={inputClass} value={draft.policy_id} onChange={set('policy_id')} placeholder="access policy ID" />}</Field>
        <Field label="Policy rule">{(c) => <input {...c} className={inputClass} value={draft.policy_rule} onChange={set('policy_rule')} placeholder="rule ID" />}</Field>
        <Field label="Usage bound">{(c) => <select {...c} className={selectClass} value={draft.usage_bound} onChange={set('usage_bound')}><option value="">Any</option><option value="lower_bound">lower bound</option><option value="ambiguous">ambiguous</option><option value="partial">partial</option><option value="none">exact (no bound)</option></select>}</Field>
        <Field label="Batch">{(c) => <select {...c} className={selectClass} value={draft.batch} onChange={set('batch')}><option value="">Any exchange</option><option value="true">Provider batches only</option><option value="false">Not batches</option></select>}</Field>
      </div>}
  </FilterBar>
}

// ---- summary -------------------------------------------------------------

type SortKey = 'requests' | 'input' | 'output' | 'cost'
const SCALE_FLOOR = 36

function tokenCell(g: api.SummaryGroup, name: api.TokenCounter): ReactNode {
  const sum = g.tokens[name]
  if (sum === undefined) return api.UNKNOWN
  // The sum includes counters that are not final; never show it bare.
  const bounded = boundedOf(g) > 0n ? `incl. ${api.formatCount(boundedOf(g).toString())} bounded` : undefined
  return <CountCell text={api.formatCount(sum)} missing={g.tokens_unknown[name]} note={bounded} />
}

const boundedOf = (g: api.SummaryGroup): bigint => api.toBig(g.bounded_usage_records ?? 0)

const hasModality = (g: api.SummaryGroup): boolean => api.MODALITY_COUNTERS.some((n) => g.modality_tokens?.[n] !== undefined)
const hasUnits = (g: api.SummaryGroup): boolean => api.UNIT_COUNTERS.some((n) => g.units?.[n] !== undefined)
const hasUnknown = (g: api.SummaryGroup): boolean => api.toBig(g.unknown_usage_records) > 0n || api.toBig(g.unknown_cost_records) > 0n || boundedOf(g) > 0n

/** Modality token splits of a group: subsets of input/output tokens. Splits no record reported are not listed (unknown, not 0). */
function modalityCell(g: api.SummaryGroup): ReactNode {
  const present = api.MODALITY_COUNTERS.filter((n) => g.modality_tokens?.[n] !== undefined)
  if (!present.length) return '—'
  return present.map((n) => <div key={n}>{api.MODALITY_LABEL[n]}: {api.formatCount(g.modality_tokens![n])}</div>)
}
/** Units of a group, each with the number of records that reported it. Units no record reported are not listed. */
function unitsCell(g: api.SummaryGroup): ReactNode {
  const present = api.UNIT_COUNTERS.filter((n) => g.units?.[n] !== undefined)
  if (!present.length) return '—'
  return present.map((n) => (
    <div key={n}>
      <div>{api.UNIT_LABEL[n]}</div>
      <div>{api.formatUnit(n, g.units![n])} <span className={muted}>({api.countNoun(g.unit_records?.[n], 'record')})</span></div>
    </div>
  ))
}
/** "2 lower bound, 1 partial" for the non-zero bound kinds of a group. */
function boundedBreakdown(groups: readonly api.SummaryGroup[]): string {
  const kinds: [string, (g: api.SummaryGroup) => api.Count | undefined][] = [['lower bound', (g) => g.lower_bound_records], ['ambiguous', (g) => g.ambiguous_usage_records], ['partial', (g) => g.partial_usage_records]]
  return kinds.map(([label, read]) => [label, api.sumCounts(groups.map(read))] as const).filter(([, n]) => n > 0n).map(([label, n]) => `${api.formatCount(n.toString())} ${label}`).join(', ')
}

/** Comparable value of a group for one sort key; null means unknown and always sorts last. */
function sortValue(g: api.SummaryGroup, key: SortKey, currency: string): bigint | null {
  if (key === 'requests') return api.toBig(g.requests)
  if (key === 'input' || key === 'output') {
    const v = g.tokens[key === 'input' ? 'input_tokens' : 'output_tokens']
    return v === undefined ? null : api.toBig(v)
  }
  const costs = g.cost.filter((c) => c.currency === currency)
  if (!costs.length) return null
  return costs.reduce((sum, c) => sum + BigInt(c.amount) * 10n ** BigInt(SCALE_FLOOR - c.scale), 0n)
}

/** Display text of one group key; batch is a boolean the server sends as "true" or "false". */
export function keyText(field: api.GroupField, value: string | undefined): string {
  if (field === 'batch') return value === 'true' ? 'provider batch' : value === 'false' ? 'not a batch' : '(none)'
  if (!value && field === 'model_id') return '(no model)'
  if (!value && field === 'tool_name') return '(no tool)'
  if (field === 'source') return value === 'reported' ? 'reported (client telemetry)' : value === 'managed' ? 'managed (through AIPlex)' : value || '(none)'
  return value || '(none)'
}
function groupLabel(g: api.SummaryGroup, fields: readonly api.GroupField[]): string {
  return fields.map((f) => keyText(f, g.key[f])).join(' · ') || 'All records'
}


function Headline({ summary }: { summary: api.UsageSummary }) {
  const costs = api.sumCosts(summary.groups)
  const input = api.tokenHeadline(summary.groups, 'input_tokens')
  const output = api.tokenHeadline(summary.groups, 'output_tokens')
  const requests = api.sumKnownCounts(summary.groups.map((g) => g.requests))
  const errors = api.sumKnownCounts(summary.groups.map((g) => g.errors))
  const denied = api.sumKnownCounts(summary.groups.map((g) => g.denied))
  const unknownCost = api.sumKnownCounts(summary.groups.map((g) => g.unknown_cost_records))
  const unknownUsage = api.sumKnownCounts(summary.groups.map((g) => g.unknown_usage_records))
  const cachedResponses = api.sumCounts(summary.groups.map((g) => g.cached_response_records))
  const bounded = api.sumCounts(summary.groups.map((g) => g.bounded_usage_records))
  const units = api.unitHeadlines(summary.groups)
  const unitNames = api.UNIT_COUNTERS.filter((n) => units[n])
  const batchRecords = api.sumCounts(summary.groups.map((g) => g.batch_records))
  const tokenLine = (label: string, t: api.TokenHeadline) => `${label} ${t.reported ? api.formatCount(t.total.toString()) : api.UNKNOWN}`
  const unreportedNote = tokenUnreportedNote(input, output)
  const tokenDetail = unreportedNote || (unknownUsage.known && unknownUsage.total > 0n) || bounded > 0n ? <div className="space-y-1">
    {unreportedNote && <p>{unreportedNote}</p>}
    {unknownUsage.known && unknownUsage.total > 0n && <p>{api.countNoun(unknownUsage.total.toString(), 'record')} reported no usage at all</p>}
    {bounded > 0n && <Notice tone="warning" role="note" className="text-xs">Not final: includes {api.countNoun(bounded.toString(), 'bounded record')} ({boundedBreakdown(summary.groups)}). Their counters are summed as reported.</Notice>}
  </div> : undefined
  const costLines: ReactNode[] =
    costs.length > 0
      ? costs.map((c) => <>{api.formatTotal(c)} <span className={muted + ' font-normal'}>{c.basis} · {api.countNoun(c.records, 'record')}</span></>)
      : unknownCost.known && unknownCost.total === 0n && cachedResponses > 0n
        ? [<>none charged <span className={muted + ' font-normal'}>({api.countNoun(cachedResponses.toString(), 'cached response')})</span></>]
        : [api.UNKNOWN]
  return <section aria-label="Usage totals" className="grid gap-4 md:grid-cols-2 xl:grid-cols-4">
    <div role="group" aria-label="Requests" className="grid"><Stat label="Requests" value={requests.known ? api.formatCount(requests.total.toString()) : api.UNKNOWN} detail={`${errors.known ? api.countNoun(errors.total.toString(), 'error') : `${api.UNKNOWN} errors`} · ${denied.known ? api.formatCount(denied.total.toString()) : api.UNKNOWN} denied · ${api.countNoun(summary.records_scanned, 'record')} scanned`} /></div>
    <div role="group" aria-label="Tokens" className="grid"><Stat label="Tokens" lines={[tokenLine('Input', input), tokenLine('Output', output)]} detail={tokenDetail} /></div>
    {(unitNames.length > 0 || batchRecords > 0n) && <div role="group" aria-label="Units" className="grid"><Stat label="Units (not tokens)"
      lines={unitNames.length === 0 ? ['No unit usage reported'] : unitNames.map((n) => <>{api.UNIT_LABEL[n]} {api.formatUnit(n, units[n]!.total.toString())} <span className={muted + ' font-normal'}>({api.countNoun(units[n]!.records.toString(), 'record')})</span></>)}
      detail={`Durations and image counts are separate from token totals and are never added to them.${batchRecords > 0n ? ` ${api.countNoun(batchRecords.toString(), 'batch record')}.` : ''}`} /></div>}
    <div role="group" aria-label="Cost" className="grid"><Stat label="Cost (per currency and basis)"
      lines={costLines}
      detail={unknownCost.known && unknownCost.total > 0n ? `${api.countNoun(unknownCost.total.toString(), 'record')} ${api.countVerb(unknownCost.total.toString())} unknown cost (no price configured and not settled by quota); they are not counted above.` : undefined} /></div>
  </section>
}

function Breakdown({ summary }: { summary: api.UsageSummary }) {
  const [sort, setSort] = useState<{ key: SortKey; dir: 'asc' | 'desc' }>({ key: 'requests', dir: 'desc' })
  const currencies = useMemo(() => [...new Set(summary.groups.flatMap((g) => g.cost.map((c) => c.currency)))].sort(), [summary])
  const [currency, setCurrency] = useState('')
  const sortCurrency = currencies.includes(currency) ? currency : currencies[0] ?? ''
  const rows = useMemo(() => {
    const sign = sort.dir === 'asc' ? 1 : -1
    return summary.groups.map((g) => ({ g, v: sortValue(g, sort.key, sortCurrency) })).sort((a, b) => {
      if (a.v === null || b.v === null) return a.v === b.v ? 0 : a.v === null ? 1 : -1
      return sign * api.compareBig(a.v, b.v)
    })
  }, [summary, sort, sortCurrency])
  const maxRequests = summary.groups.reduce((m, g) => Math.max(m, Number(g.requests)), 0)
  const bucketed = Boolean(summary.bucket)
  const hasFeedback = summary.groups.some((g) => g.feedback !== undefined)
  // A column is left out only when no row has anything to show in it. A column that holds "unknown" or a value stays.
  const showModality = summary.groups.some(hasModality)
  const showUnits = summary.groups.some(hasUnits)
  const showBatch = summary.groups.some((g) => g.batch_records !== undefined)
  const showUnknown = summary.groups.some(hasUnknown)
  const hidden = [!showModality && 'modality tokens', !showUnits && 'units', !showBatch && 'batch', !showUnknown && 'unknown'].filter(Boolean)
  const header = (key: SortKey, label: string, align?: 'right') => <Th align={align} aria-sort={sort.key === key ? (sort.dir === 'asc' ? 'ascending' : 'descending') : 'none'}>
    <Button variant="ghost" size="sm" className={align === 'right' ? '-mr-2.5' : '-ml-2.5'} aria-label={`Sort by ${label}`} onClick={() => setSort((s) => ({ key, dir: s.key === key && s.dir === 'desc' ? 'asc' : 'desc' }))}>{label}{sort.key === key ? (sort.dir === 'asc' ? ' ▲' : ' ▼') : ''}</Button>
  </Th>
  return <div className="space-y-3">
    {currencies.length > 1 && <Field label="Sort cost by currency" className="max-w-xs">{(c) => <select {...c} className={selectClass} value={sortCurrency} onChange={(e) => setCurrency(e.target.value)}>{currencies.map((cur) => <option key={cur}>{cur}</option>)}</select>}</Field>}
    <Table caption="Usage breakdown">
      <thead><tr>
        <Th>{summary.group_by.length ? summary.group_by.map(groupName).join(' · ') : 'Group'}</Th>
        {bucketed && <Th>Bucket</Th>}
        {header('requests', 'Requests', 'right')}{header('input', 'Input tokens', 'right')}{header('output', 'Output tokens', 'right')}<Th align="right">Cache write tokens</Th>{showModality && <Th title="Splits that are part of the input or output tokens">Modality tokens</Th>}{showUnits && <Th title="Durations and image counts; not tokens">Units</Th>}{showBatch && <Th align="right">Batch</Th>}{header('cost', 'Cost', 'right')}
        <Th align="right" className="whitespace-nowrap">Errors / denied</Th>{hasFeedback && <Th>Feedback</Th>}{showUnknown && <Th>Unknown</Th>}
      </tr></thead>
      <tbody>{rows.map(({ g }, i) => {
        const width = maxRequests > 0 ? Math.max(2, Math.round((Number(g.requests) / maxRequests) * 100)) : 0
        const cachedCount = g.cached_response_records !== undefined && g.cached_response_records !== null ? api.toBig(g.cached_response_records) : 0n
        const unknownCostCount = g.unknown_cost_records !== undefined && g.unknown_cost_records !== null ? api.toBig(g.unknown_cost_records) : null
        const rowCostCell = g.cost.length > 0
          ? g.cost.map((c) => <div key={`${c.currency}-${c.basis}`}>{api.formatTotal(c)} <span className={muted}>{c.basis}</span></div>)
          : unknownCostCount === 0n && cachedCount > 0n
            ? <>none charged <span className={muted}>({api.countNoun(cachedCount.toString(), 'cached response')})</span></>
            : api.UNKNOWN
        return <tr key={`${groupLabel(g, summary.group_by)}-${g.bucket_start ?? ''}-${i}`}>
          <Th rowHeader className="min-w-40">{groupLabel(g, summary.group_by)}</Th>
          {bucketed && <Td mono>{g.bucket_start ?? '—'}</Td>}
          <Td numeric><div>{api.formatCount(g.requests)}</div><div aria-hidden="true" className="ml-auto mt-1 h-1.5 w-24 rounded-md bg-surface"><div className="h-1.5 rounded-md bg-muted" style={{ width: `${width}%` }} /></div></Td>
          <Td numeric>{tokenCell(g, 'input_tokens')}</Td>
          <Td numeric>{tokenCell(g, 'output_tokens')}</Td>
          <Td numeric>{tokenCell(g, 'cache_write_tokens')}</Td>
          {showModality && <Td className="text-xs">{modalityCell(g)}</Td>}
          {showUnits && <Td className="text-xs">{unitsCell(g)}</Td>}
          {showBatch && <Td numeric>{g.batch_records === undefined ? '—' : api.formatCount(g.batch_records)}</Td>}
          <Td numeric className="whitespace-nowrap">{rowCostCell}</Td>
          <Td numeric>{api.formatCount(g.errors)} / {api.formatCount(g.denied)}</Td>
          {hasFeedback && <Td className="text-xs">{api.feedbackText(g.feedback)}</Td>}
          {showUnknown && <Td className="text-xs">{!hasUnknown(g) ? '—' : <span>{(api.toBig(g.unknown_usage_records ?? 0) > 0n || api.toBig(g.unknown_cost_records ?? 0) > 0n) && <>usage: {api.formatCount(g.unknown_usage_records)}<br />cost: {api.formatCount(g.unknown_cost_records)}</>}{boundedOf(g) > 0n && <><br />bounded: {api.formatCount(boundedOf(g).toString())} ({boundedBreakdown([g])})</>}</span>}</Td>}
        </tr>
      })}</tbody>
    </Table>
    {(showModality || showUnits) && <p className={muted}>{[showModality && 'Modality tokens are part of the input or output tokens.', showUnits && 'Units are durations and image counts, never tokens, and are not added to token totals.'].filter(Boolean).join(' ')}</p>}
    {hidden.length > 0 && <p className={muted}>Hidden: {hidden.join(', ')}; no row has a value.</p>}
    {currencies.length > 0 && <p className={muted}>Cost sorting uses {sortCurrency}; groups with no {sortCurrency} cost sort last. Settled, estimated and reported amounts are never added together.</p>}
  </div>
}

function SummarySection({ filter }: { filter: api.UsageFilter }) {
  const [groupBy, setGroupBy] = useState<api.GroupField[]>(['model_id'])
  const [bucket, setBucket] = useState<api.Bucket>('')
  const [tagKey, setTagKey] = useState('')
  const [withFeedback, setWithFeedback] = useState(false)
  const tagField: api.GroupField | undefined = /^[a-z][a-z0-9_.-]{0,31}$/.test(tagKey) ? `tag:${tagKey}` : undefined
  const fields = useMemo(() => (tagField ? [...groupBy, tagField] : groupBy), [groupBy, tagField])
  const query = useQuery({ queryKey: ['usage-summary', filter, fields, bucket, withFeedback], queryFn: () => api.usageSummary(filter, fields, bucket, { feedback: withFeedback }) })
  const toggle = (f: api.GroupField) => setGroupBy((cur) => cur.includes(f) ? cur.filter((x) => x !== f) : api.GROUP_FIELDS.filter((x) => x === f || cur.includes(x)))
  return <Section title="Usage summary">
    <Panel className="space-y-4">
      <fieldset><legend className="mb-2 text-sm font-medium text-fg">Group by</legend><div className="grid grid-cols-2 gap-x-4 gap-y-2 sm:grid-cols-3 lg:grid-cols-4">{api.GROUP_FIELDS.map((f) => <label key={f} className="flex items-center gap-2 text-sm text-fg"><input type="checkbox" className={checkboxClass} checked={groupBy.includes(f)} onChange={() => toggle(f)} />{GROUP_LABELS[f]}</label>)}</div></fieldset>
      <div className="grid items-end gap-4 sm:grid-cols-2 lg:grid-cols-3">
        <Field label="Group by tag">{(c) => <input {...c} className={inputClass} value={tagKey} onChange={(e) => setTagKey(e.target.value)} placeholder="experiment" aria-invalid={tagKey !== '' && !tagField ? true : c['aria-invalid']} />}</Field>
        <Field label="Time bucket">{(c) => <select {...c} className={selectClass} value={bucket} onChange={(e) => setBucket(e.target.value as api.Bucket)}><option value="">No buckets</option><option value="hour">Hourly</option><option value="day">Daily</option></select>}</Field>
        <label className="flex h-9 items-center gap-2 text-sm text-fg"><input type="checkbox" className={checkboxClass} checked={withFeedback} onChange={(e) => setWithFeedback(e.target.checked)} />Show feedback</label>
      </div>
    </Panel>
    {query.isPending ? <Loading label="Loading usage summary…" />
      : query.isError ? <ErrorPanel error={query.error} what="usage summaries" onRetry={() => void query.refetch()} />
      : <>
        <UsageTruncationNotice
          truncated={query.data.truncated}
          recordsScanned={query.data.records_scanned}
          completeness={query.data.completeness}
          excludedCorrelatedReported={query.data.excluded_correlated_reported}
          notes={query.data.notes}
          subject="Usage summary"
        />
        {query.data.groups.length === 0 ? <EmptyState>No usage recorded for this selection.</EmptyState> : <>{!query.data.source_split && <Headline summary={query.data} />}<Breakdown summary={query.data} /></>}
      </>}
  </Section>
}

// ---- records -------------------------------------------------------------

const none = '—'
/** What the request was for: the model, the tool called, or for discovery the connection and what was done ("local-tools (list)"). Same rule as `aiplex usage records`. */
export function recordTarget(r: Pick<api.UsageRecord, 'model_id' | 'tool_name' | 'resource_id' | 'operation'>): string {
  if (r.model_id) return r.model_id
  if (r.tool_name) return r.tool_name
  if (!r.resource_id) return none
  const what = r.operation === 'tools/list' ? 'list' : r.operation === 'initialize' ? 'initialize' : r.operation && r.operation !== 'tools/call' ? r.operation : ''
  return what ? `${r.resource_id} (${what})` : r.resource_id
}
const target = recordTarget
const counter = (r: api.UsageRecord, name: api.TokenCounter) => {
  const text = api.formatCount(r.usage?.[name])
  if (!r.usage_bound || text === api.UNKNOWN) return text
  // A bounded count is never shown bare: it is not a final exact figure.
  return r.usage_bound === 'lower_bound' ? `≥ ${text} (lower bound)` : `${text} (${api.USAGE_BOUND_LABEL[r.usage_bound]})`
}
/** Status plus, for capacity rejections, the distinct reason. */
function StatusCell({ r }: { r: api.UsageRecord }) {
  const reason = r.error_class ? api.CAPACITY_REASONS[r.error_class] : undefined
  return <><StatusBadge status={r.status} />{reason && <span className="ml-1"><Badge title={reason.text}>{reason.label}</Badge></span>}</>
}
/** The principal, else the agent, else the client; the agent on a second line when it acts for a principal. */
function CallerCell({ r }: { r: api.UsageRecord }) {
  const main = r.principal_id || r.actor_id || r.client_id
  if (!main) return <>{none}</>
  return <>
    <div><ShortId value={main} /></div>
    {r.principal_id && r.actor_id && <div className={muted}>via <ShortId value={r.actor_id} /></div>}
  </>
}
const hooksText = (h: api.UsageHooks | undefined): string => (h ? `${h.decision}${h.results?.length ? ` (${h.results.length} run${h.results.length === 1 ? '' : 's'})` : ''}${h.fail_open_used ? ' fail-open' : ''}` : none)
const labelText = (m: Record<string, string> | undefined): string => (m && Object.keys(m).length ? Object.keys(m).sort().map((k) => `${k}=${m[k]}`).join(' ') : none)

const DETAIL_FIELDS: [string, (r: api.UsageRecord) => string][] = [
  ['ID', (r) => r.id], ['Tenant', (r) => r.tenant_id], ['Started', (r) => r.started_at], ['Finished', (r) => r.finished_at], ['Latency', (r) => `${r.latency_ms} ms`],
  ['Plane', (r) => r.plane], ['Provider', (r) => r.provider || none], ['Resource', (r) => r.resource_id || none], ['Operation', (r) => r.operation || none],
  ['Model', (r) => r.model_id || none], ['Model version', (r) => r.model_version || none], ['Tool', (r) => r.tool_name || none],
  ['Principal', (r) => r.principal_id || none], ['Agent', (r) => r.actor_id || none], ['Client', (r) => r.client_id || none], ['Access point', (r) => r.access_point_id || none], ['Caller kind', (r) => r.caller_kind || none],
  ['Request ID', (r) => r.request_id || none], ['Quota attempt', (r) => r.quota_attempt_id || none],
  ['Streaming', (r) => (r.streaming ? 'yes' : 'no')], ['Status', (r) => r.status], ['HTTP status', (r) => (r.http_status ? String(r.http_status) : none)],
  ['Error class', (r) => r.error_class || none], ['Policy', (r) => r.policy_id || none], ['Policy rule', (r) => r.policy_rule || none], ['Audit policy rules', (r) => (r.audit_policy_rules?.length ? r.audit_policy_rules.join(', ') : none)], ['Source', (r) => r.source], ['Harness', (r) => (r.harness ? `${r.harness}${r.harness_version ? ` ${r.harness_version}` : ''}` : none)], ['Harness session', (r) => r.session_id || none], ['Client request ID', (r) => r.client_request_id || none], ['Caller span ID', (r) => r.caller_span_id || none], ['Tags', (r) => labelText(r.tags)], ['Hooks', (r) => hooksText(r.hooks)], ['Reported attributes', (r) => labelText(r.reported_attributes)], ['Requests', (r) => api.formatCount(r.requests)],
  ['Input tokens', (r) => counter(r, 'input_tokens')], ['Output tokens', (r) => counter(r, 'output_tokens')], ['Cache read tokens', (r) => counter(r, 'cache_read_tokens')],
  ['Cache write tokens', (r) => counter(r, 'cache_write_tokens')], ['Reasoning tokens', (r) => counter(r, 'reasoning_tokens')], ['Total tokens', (r) => counter(r, 'total_tokens')],
  ['Batch', (r) => (r.batch ? 'yes' : 'no')], ['Image size', (r) => r.image_size || none], ['Image quality', (r) => r.image_quality || none],
  ...api.MODALITY_COUNTERS.map((n): [string, (r: api.UsageRecord) => string] => [`${api.MODALITY_LABEL[n]} tokens (part of ${n.startsWith('input') ? 'input' : 'output'})`, (r) => api.formatCount(r.usage?.[n])]),
  ...api.UNIT_COUNTERS.map((n): [string, (r: api.UsageRecord) => string] => [`${api.UNIT_LABEL[n]} (unit)`, (r) => api.formatUnit(n, r.usage?.[n], r.image_size, r.image_quality)]),
  ['Cost', (r) => api.formatCost(r.cost)], ['Cost basis', (r) => r.cost.basis], ['Cost currency', (r) => r.cost.currency || none], ['Cost amount (minor units)', (r) => r.cost.amount ?? none], ['Cost scale', (r) => (r.cost.scale === undefined ? none : String(r.cost.scale))],
]


/** A copy button (and an optional link) for an identifier. */
function IdActions({ label, value, link }: { label: string; value?: string; link?: ReactNode }) {
  if (!value) return null
  return <div className="flex flex-wrap items-center gap-2 text-xs">
    <CopyButton text={value} label={label} />
    {link}
  </div>
}

/** Where a record came from: managed through AIPlex, or reported by a client's own telemetry. */
export function SourceBadge({ r }: { r: Pick<api.UsageRecord, 'source' | 'harness'> }) {
  return r.source === 'reported'
    ? <Badge title="Reported by the client's own telemetry, not measured by AIPlex. It can describe a request that also has a managed record.">{`reported${r.harness ? ` · ${r.harness}` : ''}`}</Badge>
    : <Badge title="A request AIPlex admitted and measured through an access point">managed</Badge>
}

const SCORES: [string, number][] = [['Helpful', 1], ['Not helpful', -1]]

export function RecordDrawer({ record, onClose, traceUrlTemplate, feedback, feedbackError, onRate }: { record: api.UsageRecord; onClose: () => void; traceUrlTemplate?: string; feedback?: api.UsageFeedback | null; feedbackError?: 'error' | 'not-found'; onRate?: (score: number) => void }) {
  const ref = useFocusTrap<HTMLElement>(true, onClose)
  const traceLink = api.traceURL(traceUrlTemplate, record.trace_id)
  const capacity = record.error_class ? api.CAPACITY_REASONS[record.error_class] : undefined
  return <aside ref={ref} role="dialog" aria-modal="true" aria-label="Usage record detail" tabIndex={-1} className="fixed inset-y-0 right-0 z-20 w-full max-w-md space-y-4 overflow-y-auto border-l border-line bg-raised p-6">
    <Section level={3} title="Usage record" actions={<Button variant="ghost" size="sm" onClick={onClose}>Close</Button>} />
    {record.usage_bound && <Notice tone="warning" role="note"><strong>Not a final count.</strong> {api.USAGE_BOUND_TEXT[record.usage_bound]} Any cost computed from these counters is not final either.</Notice>}
    {api.isSessionRecord(record) && <Notice tone="unknown" role="note"><strong>WebSocket session.</strong> One request was admitted and settled for the whole session; token usage reported during the session is advisory.</Notice>}
    {capacity && <Notice tone="unknown" role="note"><strong>{capacity.label}.</strong> {capacity.text}</Notice>}
    {record.batch && <Notice tone="unknown" role="note"><strong>Provider batch.</strong> This exchange created a batch job or fetched the results that settled it. Batch usage arrives only when the results are fetched through AIPlex.</Notice>}
    {record.usage === null && <Notice tone="unknown">No usage was reported for this request. Token counts are unknown, not zero.</Notice>}
    <p className="text-sm"><SourceBadge r={record} />{record.source === 'reported' && <span className={`${muted} ml-2`}>Reported by the client; AIPlex did not measure this request{record.access_point_id ? '' : ' and it did not go through an access point'}.</span>}</p>
    <div role="group" aria-label="Correlation identifiers">
      <DescriptionList items={[
        { term: 'Trace ID', detail: <span className="break-all font-mono text-xs leading-5">{record.trace_id || none}</span> },
        { term: 'Span ID', detail: <span className="break-all font-mono text-xs leading-5">{record.span_id || none}</span> },
      ]} />
      <div className="mt-2 flex flex-wrap items-center gap-3">
        <IdActions label="Trace ID" value={record.trace_id} link={traceLink && <TextLink href={traceLink} target="_blank" rel="noopener noreferrer">Open in trace viewer</TextLink>} />
        <IdActions label="Span ID" value={record.span_id} />
      </div>
    </div>
    <DescriptionList items={DETAIL_FIELDS.map(([label, read]) => ({ term: label, detail: <span className="break-all font-mono text-xs leading-5">{read(record)}</span> }))} />
    <Section level={3} title="Feedback" description={feedbackError ? (feedbackError === 'not-found' ? 'Feedback unavailable. This record may be outside the retention window.' : 'Feedback unavailable. It could not be loaded.')
      : feedback === undefined ? 'Loading feedback…'
      : feedback ? <>Latest: {feedback.score > 0 ? '+' : ''}{feedback.score}{feedback.label ? ` (${feedback.label})` : ''}, <Time value={feedback.created_at} />. Earlier entries stay in the history.</> : 'No feedback yet. No feedback is not a neutral score.'}>
      {onRate && !feedbackError && <div className="flex gap-2">{SCORES.map(([label, score]) => <Button key={label} size="sm" onClick={() => onRate(score)}>{label}</Button>)}</div>}
    </Section>
    {record.provider_limits && <Section level={3} title="Provider limits" description="Rate-limit signals the upstream provider returned for this request, as received."><CodeBlock>{JSON.stringify(record.provider_limits, null, 2)}</CodeBlock></Section>}
    <details><summary className="cursor-pointer text-sm text-fg">Raw record</summary><div className="mt-2"><CodeBlock>{JSON.stringify(record, null, 2)}</CodeBlock></div></details>
  </aside>
}

function RecordsSection({ filter }: { filter: api.UsageFilter }) {
  const [cursors, setCursors] = useState<string[]>([''])
  const [selected, setSelected] = useState<api.UsageRecord | null>(null)
  const filterKey = JSON.stringify(filter)
  useEffect(() => { setCursors(['']); setSelected(null) }, [filterKey])
  const cursor = cursors[cursors.length - 1]
  const query = useQuery({ queryKey: ['usage-records', filter, cursor], queryFn: () => api.listUsageRecords(filter, 50, cursor) })
  const page = query.data
  // The trace viewer link template and the record's feedback are optional extras: a failure to load them never hides a record.
  const config = useQuery({ queryKey: ['usage-config'], queryFn: api.getUsageConfig, retry: false, staleTime: 60_000 })
  const detail = useQuery({ queryKey: ['usage-record', selected?.id], queryFn: () => api.getUsageRecord(selected!.id), enabled: Boolean(selected), retry: false })
  const queryClient = useQueryClient()
  const rate = useMutation({ mutationFn: (score: number) => api.postFeedback(selected!.id, score), onSuccess: () => queryClient.invalidateQueries({ queryKey: ['usage-record', selected?.id] }) })
  return <Section title="Requests">
    {query.isPending ? <Loading label="Loading requests…" />
      : query.isError ? <ErrorPanel error={query.error} what="usage records" onRetry={() => void query.refetch()} />
      : !page || page.records.length === 0 ? <EmptyState>{page?.next_cursor ? (typeof page.scanned === 'number' ? `The scan window stopped early after reading ${api.countNoun(page.scanned, 'record')} with no matching requests; choose Older to keep searching.` : 'No requests matched because the scan window stopped early; choose Older to keep searching.') : cursors.length > 1 ? 'No older requests.' : 'No requests match these filters.'}</EmptyState>
      : <Table caption="Usage records, newest first">
        <thead><tr><Th>Time</Th><Th>Model / tool</Th><Th>Caller</Th><Th>Status</Th><Th align="right">Tokens in</Th><Th align="right">Tokens out</Th><Th align="right">Cost</Th><Th align="right">Latency</Th></tr></thead>
        <tbody>{page?.records.map((r) => <tr key={r.id}>
          <Td className="whitespace-nowrap"><Button variant="link" aria-label={`Open details for record ${r.id}`} onClick={() => setSelected(r)}><Time value={r.started_at} /></Button></Td>
          <Td>
            <div className="break-words">{target(r)}{api.isSessionRecord(r) && <span className="ml-1"><Badge title="WebSocket session: metered as one request; usage is advisory">session</Badge></span>}{r.batch && <span className="ml-1"><Badge title="Part of a provider batch job">batch</Badge></span>}{r.source === 'reported' && <span className="ml-1"><SourceBadge r={r} /></span>}</div>
            <div className={muted}>{r.plane}</div>
          </Td>
          <Td><CallerCell r={r} /></Td>
          <Td><StatusCell r={r} /></Td>
          <Td numeric>{counter(r, 'input_tokens')}</Td><Td numeric>{counter(r, 'output_tokens')}</Td>
          <Td numeric className="whitespace-nowrap"><div>{api.formatCost(r.cost)}{r.usage_bound && <span className={`${muted} ml-1`}>(from bounded usage)</span>}</div>{(r.cost.basis === 'settled' || r.cost.basis === 'estimated' || r.cost.basis === 'reported' || r.cost.basis === 'cached') && <div className={muted}>{r.cost.basis}{r.cost.backfilled_at ? ', backfilled' : ''}</div>}</Td>
          <Td numeric className="whitespace-nowrap">{r.latency_ms} ms</Td>
        </tr>)}</tbody>
      </Table>}
    {page && <Pager disabled={query.isFetching} page={cursors.length} previousLabel="Newer" nextLabel="Older" hasPrevious={cursors.length > 1} hasNext={!!page.next_cursor} onPrevious={() => setCursors((c) => c.slice(0, -1))} onNext={() => setCursors((c) => [...c, page.next_cursor!])} />}
    {selected && <RecordDrawer record={selected} onClose={() => setSelected(null)} traceUrlTemplate={config.data?.trace_url_template} feedback={detail.isError ? undefined : detail.isPending ? undefined : (detail.data?.feedback ?? null)} feedbackError={detail.isError ? ((detail.error as { status?: number })?.status === 404 ? 'not-found' : 'error') : undefined} onRate={config.data?.feedback && !detail.isError ? (score) => rate.mutate(score) : undefined} />}
  </Section>
}

// ---- page ----------------------------------------------------------------

export default function Usage() {
  const access = useAccess()
  const { hash, search } = useLocation()
  const [draft, setDraft] = useState<FilterDraft>(() => draftFromQuery(search))
  const [applied, setApplied] = useState<api.UsageFilter>(() => buildFilter(draftFromQuery(search)))
  // /usage#model-prices lands on the prices, which sit below the records.
  useEffect(() => {
    if (hash !== '#model-prices' || !access.isOperator) return
    document.getElementById('model-prices')?.scrollIntoView?.()
  }, [hash, access.isOperator])
  return <Page>
    <PageHeader title="Usage" description={access.isAdmin ? 'Requests, tokens and cost of every model and tool call in this tenant.' : 'Requests, tokens and cost of your own model and tool calls.'} />
    <UsageFilters draft={draft} onChange={setDraft} onApply={() => setApplied(buildFilter(draft))} />
    <SummarySection filter={applied} />
    <RecordsSection filter={applied} />
    <RequestExplanation />
    {access.isOperator && <UsagePrices />}
  </Page>
}
