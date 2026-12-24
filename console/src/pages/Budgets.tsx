import { stringifyJSON } from '@aiplex/sdk/transport'
import { useEffect, useId, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useAccess } from '../hooks/useAccess'
import { describeApiError } from '../api/errors'
import {
  PLANES, deleteBudget, errorStatus, getBudget, getBudgetStatus, invalidField, isQuotaplexRequired, isRevisionConflict, isRevisionRequired, listBudgets, previewBudgets, putBudget,
  type BudgetPreview, type BudgetPreviewRequest, type BudgetRecord, type BudgetSpec, type BudgetStatus, type GroupRef,
} from '../api/budgets'
import BudgetAdjustmentsPanel from '../components/BudgetAdjustmentsPanel'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import {
  Button, Code, ConfirmAction, DescriptionList, EmptyState, Field, LoadError, Loading, Notice, Panel, Section, StatusBadge, Table, Td, Th, Time,
  checkboxClass, inputClass, selectClass, textareaClass,
  ReloadButton,
} from '../components/ui'
import { formatTime } from '../lib/format'

const msg = (e: unknown) => {
  const d = describeApiError(e)
  return [
    d.message,
    d.retryAfter ? `Retry after ${d.retryAfter}` : '',
    d.requestId ? `Request ID: ${d.requestId}` : '',
    d.upstreamRequestId ? `Upstream request ID: ${d.upstreamRequestId}` : '',
  ].filter(Boolean).join(' · ')
}

export const QUOTAPLEX_OFF = 'QuotaPlex is not enabled on this server. Budgets are enforced by QuotaPlex, so none can be listed, saved or measured until it is enabled.'
const STALE = 'Reload first: the list may be out of date.'

function editorReadOnlyReason(spec: BudgetSpec): string | undefined {
  if (Array.isArray(spec.windows) && spec.windows.length > 0) return 'Multiple-window budgets are read-only here. Use the CLI or API to edit the complete saved specification with its current revision.'
  return undefined
}

// ── value helpers: a value the API did not send is "unknown", never 0 or blank ──

const isList = (v: unknown): v is unknown[] => Array.isArray(v)
const str = (v: unknown): string | undefined => (typeof v === 'string' ? v : undefined)
const strings = (v: unknown): string[] => (isList(v) ? v.filter((x): x is string => typeof x === 'string') : [])
const groupsOf = (v: unknown): GroupRef[] => (isList(v) ? v.filter((g): g is GroupRef => !!g && typeof (g as GroupRef).source === 'string' && typeof (g as GroupRef).id === 'string') : [])

// Money reads as elsewhere in the Console, currency first ("USD 12.50"); other units follow the figure ("200 requests").
function withUnit(v: string, unit: string | undefined, currency: string | undefined): string {
  if (unit === 'cost') return currency ? `${currency} ${v}` : v
  return unit ? `${v} ${unit}` : v
}
const amountText = (v: unknown, unit: string | undefined, currency: string | undefined) => (typeof v === 'string' && v !== '' ? withUnit(v, unit, currency) : 'unknown')

interface SpecWindowEntry {
  id?: string
  limit?: { unit?: string; currency?: string; amount?: string }
  window?: BudgetSpec['window']
}

function specWindowsOf(spec: BudgetSpec): SpecWindowEntry[] {
  return Array.isArray(spec.windows) ? (spec.windows as SpecWindowEntry[]) : []
}

function rowLimitSummary(spec: BudgetSpec): string {
  const wins = specWindowsOf(spec)
  if (wins.length > 0) {
    const first = wins[0]
    const base = amountText(first?.limit?.amount, str(first?.limit?.unit), str(first?.limit?.currency))
    return wins.length === 1 ? base : `${base} (+${wins.length - 1} more)`
  }
  const lim = spec.limit
  return amountText(lim?.amount, str(lim?.unit), str(lim?.currency))
}

function rowWindowSummary(spec: BudgetSpec): string {
  const wins = specWindowsOf(spec)
  if (wins.length > 0) {
    if (wins.length === 1) return `${wins[0].id || 'window'}: ${windowText(wins[0].window)}`
    return `${wins.length} windows (${wins.map((w) => w.id || windowText(w.window)).join(', ')})`
  }
  return windowText(spec.window)
}

function windowText(w: BudgetSpec['window'] | undefined): string {
  if (!w || typeof w !== 'object') return 'unknown'
  if (w.kind === 'calendar') return `${w.unit ?? 'unknown unit'}, ${w.time_zone ?? 'unknown time zone'}`
  if (w.kind === 'tumbling') {
    const base = typeof w.hours === 'number' ? `every ${w.hours} hours` : 'tumbling, hours unknown'
    return typeof w.anchor === 'string' && w.anchor !== '' ? `${base} (anchor ${w.anchor})` : base
  }
  return typeof w.kind === 'string' ? w.kind : 'unknown'
}

const MEMBER_LABELS: [keyof NonNullable<BudgetSpec['members']>, string, string][] = [
  ['groups', 'group', 'groups'], ['principals', 'principal', 'principals'], ['agents', 'agent', 'agents'],
  ['client_registrations', 'client registration', 'client registrations'], ['access_points', 'access point', 'access points'], ['projects', 'project', 'projects'],
  ['providers', 'provider', 'providers'], ['surfaces', 'surface', 'surfaces'], ['models', 'model', 'models'], ['model_prefixes', 'model prefix', 'model prefixes'],
]

function membersSummary(m: BudgetSpec['members']): string {
  if (m == null) return 'none'
  if (typeof m !== 'object') return 'unknown'
  const parts = MEMBER_LABELS.flatMap(([k, one, many]) => {
    const v = (m as Record<string, unknown>)[k]
    return isList(v) && v.length > 0 ? [`${v.length} ${v.length === 1 ? one : many}`] : []
  })
  return parts.length ? parts.join(', ') : 'none'
}

function membersDetail(m: BudgetSpec['members']) {
  if (m == null || typeof m !== 'object') return <span>{m == null ? 'none' : 'unknown'}</span>
  const rows = MEMBER_LABELS.flatMap(([k, , many]) => {
    const v = (m as Record<string, unknown>)[k]
    const items = k === 'groups' ? groupsOf(v).map((g) => `${g.source} / ${g.id}`) : strings(v)
    return items.length ? [<li key={k}><span className="text-muted">{many}:</span> <span className="break-all">{items.join(', ')}</span></li>] : []
  })
  return rows.length ? <ul className="space-y-0.5">{rows}</ul> : <span>none</span>
}

function unpricedLine(s: BudgetStatus, unit: string | undefined) {
  // Only a cost budget has a count of requests it could not price. Absent on a cost budget is unknown, not 0.
  if (unit !== 'cost') return null
  const n = s.unknown_cost_requests
  if (typeof n !== 'number') return <span className="block text-xs text-muted">Requests of unknown cost: unknown. The amount used may be understated.</span>
  if (n === 0) return <span className="block text-xs text-muted">0 requests of unknown cost.</span>
  return <span className="block text-xs font-medium">{n} request{n === 1 ? '' : 's'} of unknown cost in this window; their cost is not in this amount.</span>
}

function estimatedLine(s: BudgetStatus) {
  const n = s.estimated_requests
  if (typeof n !== 'number' || n === 0) return null
  return <span className="block text-xs text-muted">{n} request{n === 1 ? '' : 's'} ended without a usage report; this amount includes an estimate for {n === 1 ? 'it' : 'them'}.</span>
}

/**
 * The operator-only block of a status. internal/api/budgets.go (budgetStatus, `if !full { return st }`) leaves it out for a member's
 * view, and in the full view always sets `thresholds` (EffectiveThresholds is never empty, pkg/budgets/budgets.go:284). So a list array
 * on `thresholds` proves this is the full view and that an absent sibling list was left out by the server's `omitempty`, not unsent.
 */
const fullView = (s: BudgetStatus) => isList(s.thresholds)

function thresholdsReached(s: BudgetStatus): string {
  if (isList(s.threshold_events)) return s.threshold_events.length ? s.threshold_events.map((e) => `${e.percent}%`).join(', ') : 'none'
  // threshold_events is appended only for crossed thresholds and is omitempty (budgets.go: `for _, c := range bal.Crossed`): absent in the full view means none.
  return fullView(s) ? 'none' : 'unknown'
}

// The ledger's token counters overlap: total_tokens covers input and output, and
// cache and reasoning counts can be subsets of those. They are shown side by
// side, total first, and never added together.
const TOKEN_COUNTER_LABELS: [string, string][] = [['total_tokens', 'total'], ['input_tokens', 'input'], ['output_tokens', 'output'], ['cache_read_tokens', 'cache read'], ['cache_write_tokens', 'cache write'], ['reasoning_tokens', 'reasoning']]

function tokenCountersText(tokens: Record<string, number> | null | undefined): string {
  if (!tokens || typeof tokens !== 'object') return 'tokens unknown'
  const known = TOKEN_COUNTER_LABELS.map(([key]) => key)
  const parts = TOKEN_COUNTER_LABELS.filter(([key]) => typeof tokens[key] === 'number').map(([key, label]) => `${label} ${tokens[key]}`)
  for (const key of Object.keys(tokens).sort()) if (!known.includes(key) && typeof tokens[key] === 'number') parts.push(`${key} ${tokens[key]}`)
  return parts.length ? `tokens: ${parts.join(', ')}` : 'tokens unknown'
}

function spenderText(p: NonNullable<BudgetStatus['top_spenders']>[number], unit: string | undefined, currency: string | undefined): string {
  const parts: string[] = []
  if (unit === 'tokens') {
    parts.push(tokenCountersText(p.tokens))
  } else if (unit === 'cost') {
    const c = isList(p.cost) ? p.cost.find((x) => x && x.currency === currency) : undefined
    const amt = c ? [c.amount_decimal, c.amount].find((x) => typeof x === 'string' && x !== '') : undefined
    parts.push(amt ? `${withUnit(amt, 'cost', currency)}${c?.basis ? ` (${c.basis})` : ''}` : 'cost unknown')
    parts.push(typeof p.unknown_cost_records === 'number' ? `${p.unknown_cost_records} records of unknown cost` : 'records of unknown cost: unknown')
  } else {
    parts.push(typeof p.requests === 'number' ? `${p.requests} requests` : 'requests unknown')
  }
  if (unit !== 'requests' && typeof p.requests === 'number') parts.push(`${p.requests} requests`)
  return parts.join(', ')
}

const nameOf = (r: BudgetRecord) => (str(r.spec.display_name) || r.id)

// ── the tab ──

// A scoped adjuster has no tenant-wide list, status or override-group access.
// Read each selected definition directly. A failed read must never fall back
// to a guessed unit, the preceding target or a cached, revoked grant.
export function NamedBudgetAdjustments({ ids, tenantId }: { ids: string[]; tenantId?: string }) {
  const [selection, setSelection] = useState('')
  const id = ids.includes(selection) ? selection : ids[0]
  const budget = useQuery({
    queryKey: ['adjustment-budget', tenantId, id],
    queryFn: () => getBudget(id, tenantId),
    enabled: !!id,
    staleTime: 0,
    retry: false,
  })
  if (!id) return <Notice tone="denied">No assigned budget in this tenant.</Notice>
  return <>
    <Field label="Assigned budget">{c =>
      <select {...c} className={selectClass} value={id} onChange={e => setSelection(e.target.value)}>
        {ids.map(value => <option key={value} value={value}>{value}</option>)}
      </select>}
    </Field>
    {budget.isPending && <Loading label="Loading budget…" />}
    {budget.isError && <LoadError what={`budget ${id}`} error={msg(budget.error)} onRetry={() => void budget.refetch()} />}
    {budget.isSuccess && <TargetAdjustments key={id} record={budget.data} stale={budget.isFetching} />}
  </>
}

function TargetAdjustments({ record, group, stale }: { record: BudgetRecord; group?: string; stale: boolean }) {
  const { spec } = record
  const partition = str(spec.partition)
  if (!partition || !['per_principal', 'per_actor', 'per_principal_model', 'per_principal_project'].includes(partition)) {
    return <p className="text-xs text-muted">Per-caller adjustments and top-ups require a partitioned budget.</p>
  }
  const windows = specWindowsOf(spec)
  const limit = windows.length ? windows[0]?.limit : spec.limit
  if (!limit?.unit || (limit.unit === 'cost' && !limit.currency)) {
    return <Notice tone="denied" role="alert">Cannot verify the unit or currency for adjustments.</Notice>
  }
  return <BudgetAdjustmentsPanel
    key={`${group ?? record.id}@${record.revision}`}
    targetKind={group ? 'override_group' : 'budget'}
    targetId={group ?? record.id}
    unit={limit.unit}
    currency={limit.currency}
    partition={partition}
    windowIds={windows.map(w => w.id).filter((id): id is string => !!id)}
    stale={stale}
  />
}

/** Operators read budget definitions. Only administrators may change them. */
export default function Budgets() {
  const access = useAccess()
  const cache = useQueryClient()
  const [form, setForm] = useState<{ mode: 'create' } | { mode: 'edit'; record: BudgetRecord } | null>(null)
  const [selected, setSelected] = useState<string | null>(null)
  const [overrideGroup, setOverrideGroup] = useState('')
  const list = useQuery({ queryKey: ['budgets'], queryFn: listBudgets })
  const rows = list.data
  const off = list.isError && isQuotaplexRequired(list.error)
  const loadFailed = list.isError && !off
  const reload = () => { void list.refetch(); void cache.invalidateQueries({ queryKey: ['budget-status'] }) }
  const refresh = () => { void cache.invalidateQueries({ queryKey: ['budgets'] }); void cache.invalidateQueries({ queryKey: ['budget-status'] }) }
  const sorted = rows ? [...rows].sort((a, b) => a.id.localeCompare(b.id)) : undefined
  const detail = selected && sorted ? sorted.find((r) => r.id === selected) : undefined
  const overrideGroups = sorted ? [...new Set(sorted.map((r) => str(r.spec.override_group)).filter((g): g is string => !!g))].sort() : []
  const activeGroup = overrideGroups.includes(overrideGroup) ? overrideGroup : overrideGroups[0]
  const refBudget = activeGroup && sorted?.find(r => r.spec.override_group === activeGroup)
  const adminReason = access.reason('admin')
  const addReason = adminReason ?? (off ? QUOTAPLEX_OFF : undefined) ?? (form ? 'The budget form is already open.' : undefined)
  return <>
    <Section
      title="Budgets"
      description="A budget caps spend, tokens or requests for a team or project, above each caller's own quota. QuotaPlex enforces it."
      actions={<>
        <Button variant="primary" disabledReason={addReason} onClick={() => setForm({ mode: 'create' })}>Add budget</Button>
        <ReloadButton onClick={reload} fetching={list.isFetching} />
      </>}
    >
    {access.isAdmin && form && <BudgetForm key={form.mode === 'edit' ? `${form.record.id}@${form.record.revision ?? '?'}` : 'create'} form={form}
      others={(sorted ?? []).filter((r) => form.mode !== 'edit' || r.id !== form.record.id).map((r) => r.id)}
      onClose={() => setForm(null)} onSaved={() => { setForm(null); refresh() }} onReload={() => { setForm(null); reload() }} />}
    {list.isPending && <Loading label="Loading budgets…" />}
    {off && <Notice tone="denied" role="alert">{QUOTAPLEX_OFF}</Notice>}
    {loadFailed && !rows && <LoadError what="budgets" error={`${msg(list.error)}. This is an error, not an empty list.`} onRetry={() => void list.refetch()} />}
    {loadFailed && rows && <LoadError what="budgets" error={`${msg(list.error)}. The rows below were read earlier and may be out of date.`} onRetry={() => void list.refetch()} />}
    {sorted && !off && sorted.length === 0 && !loadFailed && <EmptyState>No budgets. Nothing limits a team or project beyond each caller's own quota.</EmptyState>}
    {sorted && !off && sorted.length > 0 && <Table caption={loadFailed ? 'Budgets (possibly out of date)' : 'Budgets'}>
      <thead><tr><Th>Budget</Th><Th align="right">Limit</Th><Th>Window</Th><Th>Members</Th><Th align="right">Used</Th><Th align="right">Remaining</Th><Th>Thresholds reached</Th><Th align="right">Revision</Th><Th><span className="sr-only">Actions</span></Th></tr></thead>
      <tbody>{sorted.map((r) => <Row key={r.id} record={r} stale={loadFailed} editing={form?.mode === 'edit' && form.record.id === r.id} open={selected === r.id}
        adminReason={adminReason} onToggle={() => setSelected(selected === r.id ? null : r.id)} onEdit={() => setForm({ mode: 'edit', record: r })} onChanged={refresh} onReload={reload} />)}</tbody>
    </Table>}
    </Section>
    {detail && !off && <Detail key={detail.id} record={detail} stale={loadFailed || list.isFetching} />}
    {overrideGroups.length > 0 && !off && (
      <Section
        title="Override group adjustments"
        description="Manage shared limit overrides and top-ups across budgets belonging to an override group."
      >
        <div className="mb-4 max-w-sm">
          <Field label="Override group">
            {(c) => (
              <select {...c} className={selectClass} value={activeGroup} onChange={(e) => setOverrideGroup(e.target.value)}>
                {overrideGroups.map((g) => <option key={g} value={g}>{g}</option>)}
              </select>
            )}
          </Field>
        </div>
        {refBudget && <TargetAdjustments record={refBudget} group={activeGroup} stale={loadFailed || list.isFetching} />}
      </Section>
    )}
  </>
}

function useStatus(id: string) {
  return useQuery({ queryKey: ['budget-status', id], queryFn: () => getBudgetStatus(id) })
}

function StatusCells({ record }: { record: BudgetRecord }) {
  const q = useStatus(record.id)
  const wins = specWindowsOf(record.spec)
  const unit = str(record.spec.limit?.unit) ?? str(wins[0]?.limit?.unit)
  const currency = str(record.spec.limit?.currency) ?? str(wins[0]?.limit?.currency)
  const s = q.data
  if (q.isPending) return <Td colSpan={3} muted role="status">Loading status…</Td>
  if (!s) {
    const why = isQuotaplexRequired(q.error) ? QUOTAPLEX_OFF : `Status unavailable: ${msg(q.error)}.`
    return <Td colSpan={3}><Notice tone="denied">{why} Used, remaining and thresholds are unknown.</Notice></Td>
  }
  return <>
    <Td numeric>
      <span>{amountText(s.spent, unit, currency)}</span>
      {s.over_limit === true && <span className="mt-1 block"><StatusBadge status="over the limit" tone="denied" /></span>}
      {unpricedLine(s, unit)}
      {estimatedLine(s)}
      {record.spec.include_tool_calls === true && <span className="block text-xs text-muted">includes tool calls</span>}
      {q.isError && <Notice tone="denied" role="alert" className="mt-1 text-left text-xs">The latest refresh of this status failed ({msg(q.error)}). Shown from the last successful refresh at {formatTime(new Date(q.dataUpdatedAt).toISOString())}.</Notice>}
    </Td>
    <Td numeric>{amountText(s.remaining, unit, currency)}</Td>
    <Td>{thresholdsReached(s)}</Td>
  </>
}

function Row({ record: r, stale, adminReason, editing, open, onToggle, onEdit, onChanged, onReload }: {
  record: BudgetRecord; stale: boolean; adminReason: string | undefined; editing: boolean; open: boolean; onToggle: () => void; onEdit: () => void; onChanged: () => void; onReload: () => void
}) {
  const [confirming, setConfirming] = useState(false)
  const known = typeof r.revision === 'number' && Number.isSafeInteger(r.revision) && r.revision > 0
  const readOnly = editorReadOnlyReason(r.spec)
  const readOnlyId = useId()
  const remove = useMutation({
    mutationFn: () => deleteBudget(r.id, r.revision as number),
    onSuccess: () => { setConfirming(false); onChanged() },
  })
  const gone = remove.isError && errorStatus(remove.error) === 404
  const conflict = remove.isError && (isRevisionConflict(remove.error) || isRevisionRequired(remove.error) || gone)
  const why = adminReason ?? (known ? (stale ? STALE : undefined) : 'The revision is unknown, so a change cannot be checked against it. Reload first.')
  return <>
    <tr>
      <Td>
        <Button variant="link" aria-expanded={open} aria-label={`${open ? 'Hide' : 'Show'} details of ${r.id}`} onClick={onToggle}>{nameOf(r)}</Button>
        {nameOf(r) !== r.id && <div><Code>{r.id}</Code></div>}
        {str(r.spec.parent) && <span className="block text-xs text-muted">under {r.spec.parent}</span>}
      </Td>
      <Td numeric>{rowLimitSummary(r.spec)}</Td>
      <Td>{rowWindowSummary(r.spec)}</Td>
      <Td>{membersSummary(r.spec.members)}</Td>
      <StatusCells record={r} />
      <Td numeric>{known ? r.revision : 'unknown'}</Td>
      <Td className="whitespace-nowrap">
        <span className="inline-flex items-center gap-2">
          <Button size="sm" disabled={editing || !!readOnly} disabledReason={why} aria-describedby={readOnly ? readOnlyId : undefined} aria-label={`Edit ${r.id}`} onClick={onEdit}>Edit</Button>
          <Button variant="danger" size="sm" disabledReason={why} aria-expanded={confirming} aria-label={`Delete ${r.id}`} onClick={() => { remove.reset(); setConfirming(true) }}>Delete</Button>
        </span>
        {readOnly && <p id={readOnlyId} className="max-w-xs whitespace-normal text-xs text-muted">{readOnly}</p>}
      </Td>
    </tr>
    {conflict && <tr><Td colSpan={9}><div className="space-y-2">
      {gone ? (
        <>
          <Notice tone="denied" role="alert">This budget no longer exists. Nothing was deleted.</Notice>
          <Button onClick={() => { setConfirming(false); remove.reset(); onReload() }}>Reload latest version</Button>
        </>
      ) : (
        <RevisionConflictNotice error={remove.error} onReload={() => { setConfirming(false); remove.reset(); onReload() }} resource={`budget ${r.id}`} />
      )}
    </div></Td></tr>}
    {confirming && !conflict && <ConfirmAction colSpan={9}
      message={<>Delete the budget <strong>{r.id}</strong>? Members stop drawing from it at once; its counters stay in the quota store until their windows end.</>}
      pending={remove.isPending} pendingLabel="Deleting…"
      onConfirm={() => remove.mutate()} onCancel={() => { setConfirming(false); remove.reset() }}
      error={remove.isError ? (isQuotaplexRequired(remove.error) ? QUOTAPLEX_OFF : `Could not delete: ${msg(remove.error)}`) : undefined} />}
  </>
}

// ── detail ──

function Detail({ record: r, stale }: { record: BudgetRecord; stale: boolean }) {
  const q = useStatus(r.id)
  const s = q.data
  const specWins = specWindowsOf(r.spec)
  const unit = str(r.spec.limit?.unit) ?? str(specWins[0]?.limit?.unit)
  const currency = str(r.spec.limit?.currency) ?? str(specWins[0]?.limit?.currency)
  const w = s?.window
  const list = (v: unknown) => (isList(v) ? v : undefined)
  const children = list(s?.children) as NonNullable<BudgetStatus['children']> | undefined
  const statusWins = list(s?.windows) as NonNullable<BudgetStatus['windows']> | undefined
  const notes = (list(s?.notes) as string[] | undefined)?.filter((n) => !aboutSpenders(n))
  const events = list(s?.threshold_events) as NonNullable<BudgetStatus['threshold_events']> | undefined
  const full = !!s && fullView(s)
  const childNote = !!notes?.some((n) => /counters are unavailable/.test(n))
  const onUnknown = unit === 'cost' ? (str(r.spec.on_unknown_cost) ?? 'deny (default)') : 'not applicable'
  const partition = str(r.spec.partition)
  const overrideGroup = str(r.spec.override_group)

  return <Section title={`Budget ${r.id}`}>
    <Panel><DescriptionList items={[
      { term: 'Members', detail: membersDetail(r.spec.members) },
      { term: 'Parent', detail: str(r.spec.parent) ?? 'none' },
      ...(partition ? [{ term: 'Partition', detail: partition }] : []),
      ...(overrideGroup ? [{ term: 'Override group', detail: `${overrideGroup}${typeof r.spec.precedence === 'number' ? ` (precedence ${r.spec.precedence})` : ''}${str(r.spec.counter_scope) ? `, counter scope ${str(r.spec.counter_scope)}` : ''}` }] : []),
      { term: 'When a cost is unknown', detail: onUnknown },
      ...(unit === 'cost' ? [{ term: 'Metering basis', detail: str(r.spec.metering_basis) ?? 'net (default)' }] : []),
      { term: 'Counts tool calls', detail: unit === 'cost' ? (r.spec.include_tool_calls === true ? 'yes' : 'no, model calls only') : 'not applicable' },
      { term: 'Thresholds', detail: isList(r.spec.thresholds) && r.spec.thresholds.length ? r.spec.thresholds.map((t) => `${t}%`).join(', ') : '50%, 80%, 100% (default)' },
      { term: 'Current window', detail: w && typeof w.start === 'string' && typeof w.end === 'string' ? <><Time value={w.start} /> to <Time value={w.end} /></> : 'unknown' },
      { term: 'Reserved', detail: amountText(s?.reserved, unit, currency) },
    ]} /></Panel>
    {q.isPending && <Loading label="Loading status…" />}
    {q.isError && <Notice tone="denied" role="alert">{isQuotaplexRequired(q.error) ? QUOTAPLEX_OFF : `Could not load this budget's status: ${msg(q.error)}.`}{s ? ` Shown from the last successful refresh at ${formatTime(new Date(q.dataUpdatedAt).toISOString())}.` : ' Its counters are unknown.'}</Notice>}
    {(specWins.length > 0 || (statusWins && statusWins.length > 0)) && (
      <Section level={3} title="Windows breakdown">
        <Table caption={`Windows of ${r.id}`}>
          <thead>
            <tr>
              <Th>Window</Th>
              <Th>Schedule</Th>
              <Th align="right">Limit</Th>
              <Th align="right">Used</Th>
              <Th align="right">Reserved</Th>
              <Th align="right">Remaining</Th>
              <Th>State</Th>
            </tr>
          </thead>
          <tbody>
            {(statusWins?.length ? statusWins : specWins.map((sw, idx) => ({
              id: sw.id || `window-${idx + 1}`,
              limit: sw.limit?.amount,
              spent: undefined,
              reserved: undefined,
              remaining: undefined,
              over_limit: undefined,
              window: undefined,
            }))).map((win) => {
              const sw = specWins.find((item) => item.id === win.id)
              const winUnit = str(sw?.limit?.unit) ?? unit
              const winCur = str(sw?.limit?.currency) ?? currency
              return (
                <tr key={win.id}>
                  <Td mono>{win.id || 'unknown'}</Td>
                  <Td>
                    <div>{sw?.window ? windowText(sw.window) : 'unknown'}</div>
                    {win.window?.start && win.window?.end && (
                      <div className="text-xs text-muted"><Time value={win.window.start} /> to <Time value={win.window.end} /></div>
                    )}
                  </Td>
                  <Td numeric>{amountText(win.limit ?? sw?.limit?.amount, winUnit, winCur)}</Td>
                  <Td numeric>{amountText(win.spent, winUnit, winCur)}</Td>
                  <Td numeric>{amountText(win.reserved, winUnit, winCur)}</Td>
                  <Td numeric>{amountText(win.remaining, winUnit, winCur)}</Td>
                  <Td>
                    <StatusBadge
                      status={win.over_limit === true ? 'over limit' : typeof win.over_limit === 'boolean' ? 'within limit' : 'unknown'}
                      tone={win.over_limit === true ? 'denied' : typeof win.over_limit === 'boolean' ? 'ok' : 'unknown'}
                    />
                  </Td>
                </tr>
              )
            })}
          </tbody>
        </Table>
      </Section>
    )}
    {s && <>
      <Section level={3} title="Threshold events">
        {events ? (events.length ? <ul className="text-sm">{events.map((e) => <li key={e.percent}>{e.percent}% reached{e.at ? <> at <Time value={e.at} /></> : ''}{typeof e.consumed === 'string' ? `, ${amountText(e.consumed, unit, currency)} used` : ''}</li>)}</ul> : <p className="text-sm">none</p>)
          : <p className="text-sm">{full ? 'none' : 'unknown: this view does not include them'}</p>}
      </Section>
      <Section level={3} title="Child budgets">
        {/* children is omitempty and a child whose counters could not be read is skipped with a note (budgets.go budgetStatus), so absent means none only without such a note. */}
        {children ? (children.length ? <ul className="text-sm">{children.map((c) => <li key={c.id}>{c.display_name || c.id}: {amountText(c.spent, c.unit, c.currency)} used of {amountText(c.limit, c.unit, c.currency)}, {amountText(c.remaining, c.unit, c.currency)} remaining</li>)}</ul> : <p className="text-sm">none</p>)
          : <p className="text-sm">{!full ? 'unknown: this view does not include them' : childNote ? 'unknown: some child counters are unavailable (see the notes)' : 'none'}</p>}
      </Section>
      <TopSpenders id={r.id} unit={unit} currency={currency} />
      {notes && notes.length > 0 && <ul className="list-disc pl-5 text-sm">{notes.map((n) => <li key={n}>{n}</li>)}</ul>}
    </>}
    <TargetAdjustments record={r} stale={stale} />
  </Section>
}

/** A note on why top spenders are missing or partial belongs in their section. */
const aboutSpenders = (note: string) => note.startsWith('top spenders ')

/** Read on its own: summing the ledger can take seconds for a busy window, and the counters above must not wait for it. */
function TopSpenders({ id, unit, currency }: { id: string; unit: string | undefined; currency: string | undefined }) {
  const denied = useAccess().reason('admin')
  const q = useQuery({
    queryKey: ['budget-status', id, 'top-spenders'],
    queryFn: () => getBudgetStatus(id, { topSpenders: true }),
    enabled: !denied,
  })
  const spenders = isList(q.data?.top_spenders) ? q.data.top_spenders : undefined
  const notes = isList(q.data?.notes) ? q.data.notes.filter(aboutSpenders) : []
  return <Section level={3} title="Top spenders">
    {denied && <p className="text-sm">{denied}</p>}
    {!denied && q.isPending && <Loading label="Summing the usage ledger…" />}
    {q.isError && <LoadError what="top spenders" error={msg(q.error)} onRetry={() => void q.refetch()} />}
    {spenders && spenders.length > 0 && <ul className="text-sm">{spenders.map((p) => <li key={p.principal_id}>{p.display || p.principal_id}: {spenderText(p, unit, currency)}</li>)}</ul>}
    {q.isSuccess && !spenders?.length && <p className="text-sm">{spenders ? 'none in this window' : 'unknown'}</p>}
    {notes.map((n) => <p key={n} className="text-xs text-muted">{n}</p>)}
  </Section>
}

// ── form ──

interface FormValues {
  id: string; displayName: string; parent: string
  unit: string; currency: string; amount: string
  windowKind: string; windowUnit: string; timeZone: string; hours: string; anchor: string
  groups: GroupRef[]; principals: string; agents: string; clients: string; accessPoints: string; projects: string
  providers: string; surfaces: string; models: string; modelPrefixes: string
  onUnknown: string; meteringBasis: string; includeTools: boolean; thresholds: string
}

export const UNITS = ['cost', 'tokens', 'requests']
export const WINDOW_KINDS = ['calendar', 'tumbling'] // Shapes this editor can change; rolling windows remain preserved as stored.
const WINDOW_UNITS = ['day', 'week', 'month']
const UNKNOWN_CONSOLE = '(not known to this Console)'
const MEMBER_KEYS = [
  'groups', 'principals', 'agents', 'client_registrations', 'access_points', 'projects',
  'providers', 'surfaces', 'models', 'model_prefixes',
] as const

const isGroup = (g: unknown) => !!g && typeof g === 'object' && typeof (g as GroupRef).source === 'string' && typeof (g as GroupRef).id === 'string'
/**
 * Stored values the form cannot show or edit faithfully. They are shown as they are and sent back exactly as stored,
 * so saving some other field never rewrites them.
 */
function keptKeys(base: BudgetSpec | null): Set<string> {
  const keep = new Set<string>()
  if (!base) return keep
  for (const k of ['display_name', 'parent'] as const) if (base[k] !== undefined && typeof base[k] !== 'string') keep.add(k)
  if (base.thresholds != null && !(isList(base.thresholds) && base.thresholds.every((t) => typeof t === 'number'))) keep.add('thresholds')
  if (base.window && (!WINDOW_KINDS.includes(base.window.kind) || base.window.minutes !== undefined || base.window.unit === 'hour' || ['reset_hour', 'day_of_month', 'weekday'].some(key => base.window?.[key] !== undefined) || (base.window.anchor !== undefined && typeof base.window.anchor !== 'string'))) keep.add('window')
  const m = base.members
  if (m && typeof m === 'object') for (const k of MEMBER_KEYS) {
    const v = (m as Record<string, unknown>)[k]
    if (v == null) continue
    if (!isList(v) || !v.every((x) => (k === 'groups' ? isGroup(x) : typeof x === 'string'))) keep.add(`members.${k}`)
  }
  return keep
}
const rawJSON = (v: unknown) => stringifyJSON(v)

const KEEP_OF: Record<string, string> = {
  displayName: 'display_name',
  thresholds: 'thresholds',
  principals: 'principals',
  agents: 'agents',
  clients: 'client_registrations',
  accessPoints: 'access_points',
  projects: 'projects',
  providers: 'providers',
  surfaces: 'surfaces',
  models: 'models',
  modelPrefixes: 'model_prefixes',
}
const lines = (v: unknown) => strings(v).join('\n')
const splitLines = (t: string) => t.split('\n').map((x) => x.trim()).filter(Boolean)

function initial(spec: BudgetSpec | null): FormValues {
  const m = spec?.members && typeof spec.members === 'object' ? spec.members : {}
  const w = spec?.window
  return {
    id: spec?.id ?? '', displayName: str(spec?.display_name) ?? '', parent: str(spec?.parent) ?? '',
    unit: str(spec?.limit?.unit) ?? 'cost', currency: str(spec?.limit?.currency) ?? '', amount: str(spec?.limit?.amount) ?? '',
    windowKind: str(w?.kind) ?? 'calendar', windowUnit: str(w?.unit) ?? 'month', timeZone: str(w?.time_zone) ?? 'UTC', hours: typeof w?.hours === 'number' ? String(w.hours) : '', anchor: str(w?.anchor) ?? '',
    groups: groupsOf(m.groups).map((g) => ({ ...g })), principals: lines(m.principals), agents: lines(m.agents), clients: lines(m.client_registrations),
    accessPoints: lines(m.access_points), projects: lines(m.projects),
    providers: lines(m.providers), surfaces: lines(m.surfaces), models: lines(m.models), modelPrefixes: lines(m.model_prefixes),
    onUnknown: str(spec?.on_unknown_cost) ?? '', meteringBasis: str(spec?.metering_basis) ?? '', includeTools: spec?.include_tool_calls === true,
    thresholds: isList(spec?.thresholds) ? spec.thresholds.join(', ') : '',
  }
}

function parseThresholds(t: string): number[] | null {
  const parts = t.split(',').map((x) => x.trim()).filter(Boolean)
  if (parts.some((p) => !/^\d{1,3}$/.test(p))) return null
  return parts.map(Number)
}

/** The specification the form states. Starts from the stored one, so a field the form does not model is sent back unchanged. */
function buildSpec(base: BudgetSpec | null, f: FormValues): BudgetSpec {
  const reason = base && editorReadOnlyReason(base)
  if (reason) throw new Error(reason)
  const keep = keptKeys(base)
  const spec: BudgetSpec = { ...(base ?? {}), id: f.id.trim() } as BudgetSpec
  const opt = (key: 'display_name' | 'parent', v: string) => { if (keep.has(key)) return; if (v.trim()) spec[key] = v.trim(); else delete spec[key] }
  opt('display_name', f.displayName); opt('parent', f.parent)
  const cost = f.unit === 'cost'
  const modelled = UNITS.includes(f.unit)   // an unit this Console does not know keeps its cost-only fields as stored
  const limit: BudgetSpec['limit'] = { ...(base?.limit ?? {}), unit: f.unit, amount: f.amount.trim() }
  if (cost) limit.currency = f.currency.trim(); else if (modelled) delete limit.currency
  spec.limit = limit
  if (!keep.has('window')) {
    const w: BudgetSpec['window'] = { ...(base?.window ?? {}), kind: f.windowKind }
    if (f.windowKind === 'calendar') {
      w.unit = f.windowUnit
      w.time_zone = f.timeZone.trim()
      delete w.hours
      if (base?.window?.kind === 'tumbling') delete w.anchor
    } else {
      w.hours = Number(f.hours)
      delete w.unit
      delete w.time_zone
      if (f.anchor.trim()) w.anchor = f.anchor.trim()
      else delete w.anchor
    }
    spec.window = w
  } else if (base) spec.window = base.window
  const members: NonNullable<BudgetSpec['members']> = { ...(base?.members && typeof base.members === 'object' ? base.members : {}) }
  const setList = (key: string, v: unknown[]) => { if (keep.has(`members.${key}`)) return; if (v.length) members[key] = v; else delete members[key] }
  // a group keeps any fields of its own the form does not model
  setList('groups', f.groups.map((g) => ({ ...g, source: g.source.trim(), id: g.id.trim() })).filter((g) => g.source || g.id))
  setList('principals', splitLines(f.principals)); setList('agents', splitLines(f.agents)); setList('client_registrations', splitLines(f.clients))
  setList('access_points', splitLines(f.accessPoints)); setList('projects', splitLines(f.projects))
  setList('providers', splitLines(f.providers)); setList('surfaces', splitLines(f.surfaces))
  setList('models', splitLines(f.models)); setList('model_prefixes', splitLines(f.modelPrefixes))
  if (Object.keys(members).length) spec.members = members; else delete spec.members
  if (cost) { if (f.onUnknown) spec.on_unknown_cost = f.onUnknown; else delete spec.on_unknown_cost } else if (modelled) delete spec.on_unknown_cost
  if (cost) { if (f.meteringBasis) spec.metering_basis = f.meteringBasis; else delete spec.metering_basis } else if (modelled) delete spec.metering_basis
  if (cost) { if (f.includeTools) spec.include_tool_calls = true; else delete spec.include_tool_calls } else if (modelled) delete spec.include_tool_calls
  if (!keep.has('thresholds')) { const th = parseThresholds(f.thresholds); if (th && th.length) spec.thresholds = th; else delete spec.thresholds }
  return spec
}

function problems(f: FormValues, creating: boolean, keep: Set<string>): string[] {
  const out: string[] = []
  if (creating && !f.id.trim()) out.push('Enter an ID.')
  if (!f.amount.trim()) out.push('Enter the limit amount.')
  if (f.unit === 'cost' && !f.currency.trim()) out.push('A cost limit needs a currency.')
  if (!keep.has('window') && f.windowKind === 'calendar' && !f.timeZone.trim()) out.push('A calendar window needs a time zone.')
  if (!keep.has('window') && f.windowKind === 'tumbling' && !(Number.isInteger(Number(f.hours)) && Number(f.hours) > 0 && f.hours.trim() !== '')) out.push('A tumbling window needs a whole number of hours.')
  if (!keep.has('thresholds') && parseThresholds(f.thresholds) === null) out.push('Thresholds are whole percentages separated by commas.')
  return out
}

function GroupRows({ prefix, groups, disabled, onChange }: { prefix: string; groups: GroupRef[]; disabled: boolean; onChange: (g: GroupRef[]) => void }) {
  return <div className="space-y-2">
    {groups.map((g, i) => <div key={i} className="flex flex-wrap items-end gap-2">
      <Field label="Source (issuer or provider)" className="min-w-40 flex-1">{(c) => <input {...c} aria-label={`${prefix} group source ${i + 1}`} className={inputClass} value={g.source} disabled={disabled} onChange={(e) => onChange(groups.map((x, j) => (j === i ? { ...x, source: e.target.value } : x)))} />}</Field>
      <Field label="Group ID" className="min-w-40 flex-1">{(c) => <input {...c} aria-label={`${prefix} group ID ${i + 1}`} className={inputClass} value={g.id} disabled={disabled} onChange={(e) => onChange(groups.map((x, j) => (j === i ? { ...x, id: e.target.value } : x)))} />}</Field>
      <Button disabled={disabled} aria-label={`Remove ${prefix.toLowerCase()} group ${i + 1}`} onClick={() => onChange(groups.filter((_, j) => j !== i))}>Remove</Button>
    </div>)}
    <Button size="sm" disabled={disabled} onClick={() => onChange([...groups, { source: '', id: '' }])}>Add {prefix.toLowerCase()} group</Button>
  </div>
}

function BudgetForm({ form, others, onClose, onSaved, onReload }: {
  form: { mode: 'create' } | { mode: 'edit'; record: BudgetRecord }; others: string[]
  onClose: () => void; onSaved: () => void; onReload: () => void
}) {
  const editing = form.mode === 'edit' ? form.record : null
  const [f, setF] = useState<FormValues>(() => initial(editing?.spec ?? null))
  const set = <K extends keyof FormValues>(k: K, v: FormValues[K]) => { setF((p) => ({ ...p, [k]: v })); save.reset(); setConflict(false) }
  const [conflict, setConflict] = useState(false)
  // The form opens below the table: move focus into it so a keyboard user is not left at the top of the page.
  const first = useRef<HTMLDivElement>(null)
  useEffect(() => {
    first.current?.querySelector<HTMLElement>('input:not([disabled]), select:not([disabled])')?.focus()
    first.current?.scrollIntoView?.({ block: 'nearest' })
  }, [])
  const save = useMutation({
    mutationFn: () => putBudget(buildSpec(editing?.spec ?? null, f), editing ? (editing.revision as number) : 0),
    onSuccess: onSaved,
    // A conflict on create (If-Match 0) means the id exists: the form stays editable and says so. Only an edit is "changed since read".
    onError: (e) => setConflict(editing !== null && (isRevisionConflict(e) || isRevisionRequired(e) || errorStatus(e) === 404)),
  })
  const keep = keptKeys(editing?.spec ?? null)
  const issues = problems(f, !editing, keep)
  const locked = save.isPending || conflict
  const cost = f.unit === 'cost'
  const parents = f.parent && !others.includes(f.parent) ? [...others, f.parent] : others
  const kept = (label: string, raw: unknown) => <p className="text-sm"><span className="font-medium">{label}:</span> <span className="break-all"><Code>{rawJSON(raw)}</Code></span> <span className="text-xs text-muted">This value is not one the form can edit. It is kept as stored.</span></p>
  const stored = editing?.spec as BudgetSpec | undefined
  const input = (label: string, key: 'id' | 'displayName' | 'currency' | 'amount' | 'timeZone' | 'hours' | 'anchor' | 'thresholds', extra?: { placeholder?: string; disabled?: boolean }) =>
    keep.has(KEEP_OF[key] ?? '') ? kept(label, stored?.[KEEP_OF[key] as string])
    : <Field label={label}>{(c) => <input {...c} className={inputClass} value={f[key]} disabled={locked || extra?.disabled} placeholder={extra?.placeholder} onChange={(e) => set(key, e.target.value)} />}</Field>
  const area = (label: string, key: 'principals' | 'agents' | 'clients' | 'accessPoints' | 'projects' | 'providers' | 'surfaces' | 'models' | 'modelPrefixes') =>
    keep.has(`members.${KEEP_OF[key]}`) ? kept(label, (stored?.members as Record<string, unknown> | undefined)?.[KEEP_OF[key] as string])
    : <Field label={label}>{(c) => <textarea {...c} rows={2} className={textareaClass} value={f[key]} disabled={locked} placeholder="One per line" onChange={(e) => set(key, e.target.value)} />}</Field>
  return <Section title={editing ? `Edit budget ${editing.id}` : 'Add budget'}><Panel className="space-y-4">
    <div ref={first} className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      {input('Budget ID', 'id', { disabled: !!editing, placeholder: 'For example platform-eng-monthly' })}
      {input('Display name, optional', 'displayName')}
      {keep.has('parent') ? kept('Parent budget', stored?.parent) : <Field label="Parent budget, optional">{(c) => <select {...c} className={selectClass} value={f.parent} disabled={locked} onChange={(e) => set('parent', e.target.value)}>
        <option value="">none</option>{parents.map((p) => <option key={p} value={p}>{p}</option>)}</select>}</Field>}
    </div>
    <fieldset className="grid grid-cols-1 gap-3 sm:grid-cols-3" disabled={locked}>
      <legend className="mb-2 text-sm font-medium text-fg">Limit</legend>
      <Field label="Limit unit">{(c) => <select {...c} className={selectClass} value={f.unit} onChange={(e) => set('unit', e.target.value)}>{UNITS.map((u) => <option key={u} value={u}>{u}</option>)}{!UNITS.includes(f.unit) && <option value={f.unit}>{f.unit} {UNKNOWN_CONSOLE}</option>}</select>}</Field>
      {cost && input('Currency', 'currency', { placeholder: 'USD' })}
      {input('Limit amount', 'amount', { placeholder: cost ? '250.00' : 'A whole number' })}
    </fieldset>
    {keep.has('window') ? kept('Window', stored?.window) : <>
    <fieldset className="grid grid-cols-1 gap-3 sm:grid-cols-3" disabled={locked}>
      <legend className="mb-2 text-sm font-medium text-fg">Window</legend>
      <Field label="Window kind">{(c) => <select {...c} className={selectClass} value={f.windowKind} onChange={(e) => set('windowKind', e.target.value)}><option value="calendar">calendar</option><option value="tumbling">tumbling</option></select>}</Field>
      {f.windowKind === 'calendar' ? <>
        <Field label="Window unit">{(c) => <select {...c} className={selectClass} value={f.windowUnit} onChange={(e) => set('windowUnit', e.target.value)}>{WINDOW_UNITS.map((u) => <option key={u} value={u}>{u}</option>)}{!WINDOW_UNITS.includes(f.windowUnit) && <option value={f.windowUnit}>{f.windowUnit} {UNKNOWN_CONSOLE}</option>}</select>}</Field>
        {input('Time zone', 'timeZone', { placeholder: 'An IANA zone, for example Europe/Berlin' })}
      </> : <>
        {input('Window hours', 'hours', { placeholder: 'Length of each window in hours' })}
        {input('Window anchor (UTC RFC 3339)', 'anchor', { placeholder: '2026-01-05T00:00:00Z (default: 2024-01-01T00:00:00Z)' })}
      </>}
    </fieldset>
    </>}
    <fieldset className="space-y-3" disabled={locked}>
      <legend className="mb-2 text-sm font-medium text-fg">Members (a request draws from the budget when any selector matches)</legend>
      {keep.has('members.groups') ? kept('Groups', (stored?.members as Record<string, unknown> | undefined)?.groups) : <div className="space-y-1.5"><p className="text-sm font-medium text-fg">Groups</p><GroupRows prefix="Member" groups={f.groups} disabled={locked} onChange={(g) => set('groups', g)} /></div>}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        {area('Principals', 'principals')}{area('Agents', 'agents')}{area('Client registrations', 'clients')}
        {area('Access points', 'accessPoints')}{area('Projects', 'projects')}{area('Providers', 'providers')}
        {area('Surfaces', 'surfaces')}{area('Models', 'models')}{area('Model prefixes', 'modelPrefixes')}
      </div>
    </fieldset>
    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      {cost && <Field label="On unknown cost">{(c) => <select {...c} className={selectClass} value={f.onUnknown} disabled={locked} onChange={(e) => set('onUnknown', e.target.value)}>
          <option value="">default (deny)</option><option value="deny">deny: refuse a request whose cost cannot be computed</option><option value="allow_and_flag">allow_and_flag: admit it and count it as unknown cost</option>{!['', 'deny', 'allow_and_flag'].includes(f.onUnknown) && <option value={f.onUnknown}>{f.onUnknown} {UNKNOWN_CONSOLE}</option>}</select>}</Field>}
      {cost && <Field label="Metering basis" hint="Choose whether a cost budget meters contracted net or gross list spend.">{(c) => <select {...c} className={selectClass} value={f.meteringBasis} disabled={locked} onChange={(e) => set('meteringBasis', e.target.value)}>
          <option value="">default (net)</option><option value="net">net: contracted spend after discounts</option><option value="gross">gross: list spend before discounts</option>{!['', 'net', 'gross'].includes(f.meteringBasis) && <option value={f.meteringBasis}>{f.meteringBasis} {UNKNOWN_CONSOLE}</option>}</select>}</Field>}
      {input('Thresholds (percent), optional', 'thresholds', { placeholder: 'Empty: 50, 80, 100' })}
    </div>
    {cost && <label className="flex items-start gap-2 text-sm"><input type="checkbox" className={`${checkboxClass} mt-0.5`} checked={f.includeTools} disabled={locked} onChange={(e) => set('includeTools', e.target.checked)} />
      <span>Include tool calls: also count managed tool calls at the quota policy's price. Without it a cost budget counts model calls only.</span></label>}
    {!cost && UNITS.includes(f.unit) && <p className="text-xs text-muted">Currency, unknown-cost handling and tool-call counting apply to cost budgets only and are not sent for a {f.unit} budget.</p>}
    <Preview base={editing?.spec ?? null} f={f} issues={issues} />
    {conflict && (editing && errorStatus(save.error) === 404 ? (
      <><Notice tone="denied" role="alert">This budget no longer exists. Nothing was saved.</Notice>
        <Button onClick={onReload}>Reload latest version</Button></>
    ) : (
      <RevisionConflictNotice error={save.error} onReload={onReload} resource={editing ? `budget ${editing.id}` : undefined} />
    ))}
    {save.isError && !conflict && !(!editing && isRevisionConflict(save.error)) && <Notice tone="denied" role="alert">{isQuotaplexRequired(save.error) ? QUOTAPLEX_OFF : `Could not save: ${msg(save.error)}${invalidField(save.error) ? ` (field ${invalidField(save.error)})` : ''}`}</Notice>}
    {save.isError && !editing && isRevisionConflict(save.error) && <Notice tone="denied" role="alert">A budget with this ID already exists. Edit that one instead.</Notice>}
    {issues.length > 0 && <ul className="list-disc pl-5 text-xs text-muted">{issues.map((i) => <li key={i}>{i}</li>)}</ul>}
    <div className="flex gap-2">
      <Button variant="primary" disabled={issues.length > 0 || locked} onClick={() => { setConflict(false); save.mutate() }}>{save.isPending ? 'Saving…' : editing ? 'Save changes' : 'Create budget'}</Button>
      <Button disabled={save.isPending} onClick={onClose}>Cancel</Button>
    </div>
  </Panel></Section>
}

// ── preview ──

function Preview({ base, f, issues }: { base: BudgetSpec | null; f: FormValues; issues: string[] }) {
  const [principal, setPrincipal] = useState('')
  const [agent, setAgent] = useState('')
  const [client, setClient] = useState('')
  const [groups, setGroups] = useState<GroupRef[]>([])
  const [accessPoint, setAccessPoint] = useState('')
  const [surface, setSurface] = useState('')
  const [plane, setPlane] = useState<string>('llmplex')
  const request = (): BudgetPreviewRequest => ({
    subject: {
      ...(principal.trim() ? { principal: principal.trim() } : {}), ...(agent.trim() ? { agent: agent.trim() } : {}), ...(client.trim() ? { client: client.trim() } : {}),
      ...(groups.some((g) => g.source.trim() || g.id.trim()) ? { groups: groups.filter((g) => g.source.trim() || g.id.trim()).map((g) => ({ source: g.source.trim(), id: g.id.trim() })) } : {}),
    },
    ...(accessPoint.trim() ? { access_point: accessPoint.trim() } : {}),
    ...(surface.trim() ? { surface: surface.trim() } : {}),
    plane,
    draft: buildSpec(base, f),
  })
  const snapshot = stringifyJSON(request())
  // Each answer carries the snapshot it was asked for, and only the newest request may set the answer: an older one arriving last is dropped.
  const [answer, setAnswer] = useState<{ snapshot: string; result: BudgetPreview } | null>(null)
  const latest = useRef(0)
  const run = useMutation({
    mutationFn: (v: { req: BudgetPreviewRequest; snapshot: string; seq: number }) => previewBudgets(v.req),
    onSuccess: (result, v) => { if (v.seq === latest.current) setAnswer({ snapshot: v.snapshot, result }) },
  })
  const current = answer !== null && answer.snapshot === snapshot
  return <fieldset className="space-y-3 rounded-md border border-line p-3">
    <legend className="px-1 text-sm font-medium text-fg">Preview this draft</legend>
    <p className="text-xs text-muted">Ask the server which budgets a hypothetical request would draw from, with this draft included. Nothing is saved and nothing in the caller is verified. Name a caller or an access point: with neither, no member selector can match.</p>
    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <Field label="Preview principal">{(c) => <input {...c} className={inputClass} value={principal} onChange={(e) => setPrincipal(e.target.value)} />}</Field>
      <Field label="Preview agent">{(c) => <input {...c} className={inputClass} value={agent} onChange={(e) => setAgent(e.target.value)} />}</Field>
      <Field label="Preview client registration">{(c) => <input {...c} className={inputClass} value={client} onChange={(e) => setClient(e.target.value)} />}</Field>
      <Field label="Preview access point">{(c) => <input {...c} className={inputClass} value={accessPoint} onChange={(e) => setAccessPoint(e.target.value)} />}</Field>
      <Field label="Preview surface">{(c) => <input {...c} className={inputClass} value={surface} placeholder="Optional model surface ID" onChange={(e) => setSurface(e.target.value)} />}</Field>
      <Field label="Preview plane">{(c) => <select {...c} className={selectClass} value={plane} onChange={(e) => setPlane(e.target.value)}>{PLANES.map((p) => <option key={p} value={p}>{p}</option>)}</select>}</Field>
    </div>
    <div className="space-y-1.5"><p className="text-sm font-medium text-fg">Preview groups</p><GroupRows prefix="Preview" groups={groups} disabled={false} onChange={setGroups} /></div>
    <Button disabled={issues.length > 0} disabledReason={issues.length > 0 ? `Complete the form first: ${issues[0]}` : undefined} onClick={() => { latest.current += 1; run.mutate({ req: request(), snapshot, seq: latest.current }) }}>Preview</Button>
    {run.isPending && <Loading label="Previewing…" />}
    {run.isError && <Notice tone="denied" role="alert">{isQuotaplexRequired(run.error) ? QUOTAPLEX_OFF : `Could not preview: ${msg(run.error)}`}</Notice>}
    {answer && !current && <p role="status" className="text-sm text-muted">The form changed since this preview. Preview again.</p>}
    {current && answer && <PreviewResult p={answer.result} />}
  </fieldset>
}

function PreviewResult({ p }: { p: BudgetPreview }) {
  const draws = isList(p.draws) ? p.draws : undefined
  const skipped = isList(p.skipped) ? p.skipped : undefined
  const overrideGroups = isList(p.override_groups) ? p.override_groups : undefined
  const superseded = isList(p.superseded)
    ? p.superseded
    : overrideGroups
      ? overrideGroups.flatMap((g) => (isList(g.superseded) ? g.superseded : []))
      : undefined
  const conflicts = isList(p.conflicts)
    ? p.conflicts
    : overrideGroups
      ? overrideGroups.flatMap((g) => (g.conflict ? [g.conflict] : []))
      : undefined
  const notes = isList(p.notes) ? p.notes : undefined
  return <div className="space-y-2 text-sm" role="region" aria-label="Preview result">
    {p.draft ? (p.draft.valid
      ? <p>The draft is valid.</p>
      : <Notice tone="denied" role="alert">The draft is not valid{p.draft.field ? ` (field ${p.draft.field})` : ''}: {p.draft.error ?? 'no reason given'}. It is not part of the answer below and could not be saved.</Notice>)
      : <p>The server did not report whether the draft is valid.</p>}
    {conflicts && conflicts.length > 0 && (
      <Notice tone="denied" role="alert" className="space-y-2">
        <p className="font-semibold">Override group conflict: equal precedence prevents live admission (409 QUOTA_BUDGET_AMBIGUOUS).</p>
        <ul className="space-y-1.5">
          {conflicts.map((c, idx) => (
            <li key={`${c.override_group}-${c.precedence}-${idx}`} className="space-y-0.5">
              <div>
                Override group <Code nowrap>{c.override_group}</Code>, precedence {c.precedence}
                {isList(c.budget_ids) && c.budget_ids.length > 0 && (
                  <>
                    , tied budgets:{' '}
                    {c.budget_ids.map((id, j) => (
                      <span key={id}>
                        {j > 0 ? ', ' : ''}
                        <Code nowrap>{id}</Code>
                      </span>
                    ))}
                  </>
                )}
              </div>
              {c.message && <p className="text-xs">{c.message}</p>}
            </li>
          ))}
        </ul>
      </Notice>
    )}
    <p>Plane {p.plane ?? 'unknown'}{p.access_point ? `, access point ${p.access_point}` : ''}{p.project ? `, project ${p.project}` : ''}{p.surface ? `, surface ${p.surface}` : ''}.</p>
    <Section level={3} title="Would draw from">
      {draws ? (draws.length ? <ul className="space-y-2">{draws.map((d) => {
        const resolvedWindows = isList(d.resolved_windows) ? d.resolved_windows : undefined
        return (
          <li key={d.id}>
            <strong>{d.display_name || d.id}</strong>{d.draft && ' (this draft)'}: {amountText(d.limit, d.unit, d.currency)}, {windowText(d.window)}
            {d.parent ? `, under ${d.parent}` : ''}
            {d.direct === true ? ', matched directly' : d.via_child ? `, through its child ${d.via_child}` : ''}
            {d.include_tool_calls === true && ', counts tool calls'}
            {(d.override_group || d.counter_scope || typeof d.precedence === 'number') && (
              <span className="block text-xs text-muted">
                {[
                  d.override_group ? `override group ${d.override_group}` : '',
                  typeof d.precedence === 'number' ? `precedence ${d.precedence}` : '',
                  d.counter_scope ? `counter scope ${d.counter_scope}` : '',
                ].filter(Boolean).join(', ')}
              </span>
            )}
            {resolvedWindows && resolvedWindows.length > 0 ? (
              resolvedWindows.length === 1 && !resolvedWindows[0].window_id ? (
                <span className="block text-xs text-muted">
                  Resolved window: <Time value={resolvedWindows[0].window_start} /> to <Time value={resolvedWindows[0].window_end} /> (next reset)
                </span>
              ) : (
                <ul className="mt-1 space-y-0.5 text-xs text-muted">
                  {resolvedWindows.map((rw, idx) => (
                    <li key={rw.window_id || `${idx}-${rw.window_start}`}>
                      {rw.window_id ? <><Code nowrap>{rw.window_id}</Code>: </> : null}
                      {amountText(rw.limit, rw.unit, rw.currency)}, <Time value={rw.window_start} /> to <Time value={rw.window_end} /> (next reset)
                    </li>
                  ))}
                </ul>
              )
            ) : (d.window_start || d.window_end) ? (
              <span className="block text-xs text-muted">
                Resolved window: <Time value={d.window_start} /> to <Time value={d.window_end} /> (next reset)
              </span>
            ) : null}
            {isList(d.reasons) && d.reasons.length > 0 && <span className="block text-xs text-muted">Matched by {d.reasons.join('; ')}</span>}
          </li>
        )
      })}</ul> : <p>No budget would count this request.</p>) : <p>unknown: the server did not list the budgets.</p>}
    </Section>
    {superseded && superseded.length > 0 && (
      <Section level={3} title="Superseded override tiers">
        <ul className="space-y-1.5">
          {superseded.map((s) => (
            <li key={`${s.override_group}:${s.id}`}>
              <strong>{s.display_name || s.id}</strong>
              {s.display_name && s.display_name !== s.id ? <> (<Code nowrap>{s.id}</Code>)</> : null}
              {' '}in override group <Code nowrap>{s.override_group}</Code> (precedence {s.precedence})
              {' '}was superseded by <Code nowrap>{s.winner_id}</Code> (precedence {s.winner_precedence})
              {isList(s.reasons) && s.reasons.length > 0 && (
                <span className="block text-xs text-muted">Matched by {s.reasons.join('; ')}</span>
              )}
            </li>
          ))}
        </ul>
      </Section>
    )}
    <Section level={3} title="Matched but not counted">
      {skipped ? (skipped.length ? <ul>{skipped.map((s) => <li key={s.id}><strong>{s.id}</strong>: {s.reason}</li>)}</ul> : <p>none</p>) : <p>unknown</p>}
    </Section>
    {notes && notes.length > 0 && <ul className="list-disc pl-5">{notes.map((n) => <li key={n}>{n}</li>)}</ul>}
  </div>
}
