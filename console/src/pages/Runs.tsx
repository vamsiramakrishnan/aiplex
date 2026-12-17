import { useCapability } from '../hooks/useCapability'
import { useRef, useState } from 'react'
import ShortId from '../components/ShortId'
import { useRunTimelineSSE } from '../hooks/useRunTimelineSSE'
import { useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query'
import {
  ExecutionEventKind,
  ExecutionRun,
  OperatorAudit,
  getRunsHealth,
  listOperatorAudit,
  listRunBudgets,
  listRunEffects,
  listRunObligations,
  listRuns,
  runCancel,
  runCompensate,
  runReconcile,
  runRedrive,
  runSignal,
} from '../api/client'
import { describeApiError } from '../api/errors'
import { UNKNOWN, formatMoney } from '../api/usage'
import {
  Page, PageHeader, Pager, Section, Panel, Button, Table, Th, Td, EmptyState, Loading, LoadError, Field, inputClass,
  checkboxClass, ConfirmAction, FilterBar, DescriptionList, Code, CodeBlock, Badge, StatusBadge, Notice, TextLink, Time,
} from '../components/ui'
import type { Tone } from '../components/ui'

// Each journal entry from Tape gets a status tone so a reader can scan a long timeline and spot what is
// unknown, denied or waiting. The kinds are typed in the wire contract.
// 'neutral' kinds are plain journal entries: they get a bordered Badge, and terminal/unknown events never render ok/green when outcome is unknown.
const KIND_STYLE: Record<ExecutionEventKind, { tone: Tone | 'neutral'; label: string }> = {
  'run.started':        { tone: 'neutral', label: 'run started' },
  'run.completed':      { tone: 'unknown', label: 'completed' },
  'run.failed':         { tone: 'denied', label: 'failed' },
  'decision.recorded':  { tone: 'neutral', label: 'decision' },
  'effect.begin':       { tone: 'neutral', label: 'effect begin' },
  'effect.confirmed':   { tone: 'ok', label: 'effect confirmed' },
  'effect.failed':      { tone: 'denied', label: 'effect failed' },
  'effect.unknown':     { tone: 'unknown', label: 'unknown' },
  'effect.duplicate':   { tone: 'warning', label: 'duplicate' },
  'obligation.created': { tone: 'neutral', label: 'obligation' },
  'gate.waiting':       { tone: 'warning', label: 'waiting on gate' },
  'timer.scheduled':    { tone: 'neutral', label: 'timer' },
  'budget.charged':     { tone: 'neutral', label: 'budget' },
  'policy.violation':   { tone: 'denied', label: 'policy violation' },
  'run.compacted':      { tone: 'neutral', label: 'archived' },
}

const EFFECT_TONE: Record<string, Tone> = { confirmed: 'ok', failed: 'denied', duplicate: 'warning', [UNKNOWN]: 'unknown' }

// The run API reports charges as a float number of US dollars. It is shown with its currency code and never
// rounded to cents, so USD 0.000112 does not read as zero.
function formatUSD(amount: number): string {
  if (!Number.isFinite(amount)) return UNKNOWN
  let text = amount.toLocaleString('en-US', { maximumSignificantDigits: 12, useGrouping: false })
  if (!text.includes('.')) text += '.00'
  else if (/\.\d$/.test(text)) text += '0'
  return `USD ${text}`
}

const TAPE_GUIDE = 'https://github.com/vamsiramakrishnan/aiplex/blob/main/docs-site/docs/guides/runs.md'

interface Filters {
  tenant_id: string
  agent_id: string
  has_unknown_effects: boolean
  has_obligations: boolean
}

const NO_FILTERS: Filters = { tenant_id: '', agent_id: '', has_unknown_effects: false, has_obligations: false }

export default function Runs() {
  const [filters, setFilters] = useState<Filters>(NO_FILTERS)
  const [cursors, setCursors] = useState<string[]>([])
  const cursor = cursors.at(-1)
  const filtered = filters.tenant_id !== '' || filters.agent_id !== '' || filters.has_unknown_effects || filters.has_obligations
  const [selected, setSelected] = useState<string | null>(null)

  const changeFilters = (next: Filters) => {
    setFilters(next)
    setCursors([])
  }

  const runs = useQuery({
    queryKey: ['runs', filters, cursor ?? ''],
    queryFn: () => listRuns({
      tenant_id: filters.tenant_id || undefined,
      agent_id: filters.agent_id || undefined,
      has_unknown_effects: filters.has_unknown_effects || undefined,
      has_obligations: filters.has_obligations || undefined,
      cursor,
    }),
    refetchInterval: 5_000,
  })

  const pageData = runs.data
  const nextCursor = pageData?.next_cursor
  const truncated = Boolean(pageData?.truncated)
  const scanned = pageData?.scanned

  return (
    <Page>
      <PageHeader
        title="Runs"
        description="Durable agent runs recorded by Tape: what each agent decided, attempted, confirmed, replayed, compensated or left unknown."
      />

      <FiltersBar filters={filters} onChange={changeFilters} />

      {runs.isLoading && <Loading label="Loading runs" />}
      {runs.isError && <LoadError what="runs" error={new Error(describeApiError(runs.error).summary)} onRetry={() => void runs.refetch()} />}
      {pageData && (truncated || (typeof scanned === 'number' && nextCursor)) && (
        <Notice tone="warning" role="note">
          {typeof scanned === 'number'
            ? `Scanned the newest ${scanned.toLocaleString()} run(s); results were bounded before reaching older history.`
            : 'Run list was truncated; older runs may exist.'}
        </Notice>
      )}

      {pageData && pageData.runs.length === 0 && (nextCursor
        ? (
          <EmptyState
            action={
              <div className="flex flex-wrap gap-2">
                {cursors.length > 0 && <Button onClick={() => setCursors(cs => cs.slice(0, -1))}>Newer</Button>}
                <Button variant="primary" onClick={() => setCursors(cs => [...cs, nextCursor])}>Older</Button>
                {filtered && <Button onClick={() => changeFilters(NO_FILTERS)}>Clear filters</Button>}
              </div>
            }
          >
            {typeof scanned === 'number'
              ? `No matching runs in the ${scanned.toLocaleString()} scanned run(s) of this window. Check Older to scan further back.`
              : 'No matching runs in this scanned window. Check Older to scan further back.'}
          </EmptyState>
        )
        : filtered
          ? (
            <EmptyState
              action={
                <div className="flex flex-wrap gap-2">
                  {cursors.length > 0 && <Button onClick={() => setCursors(cs => cs.slice(0, -1))}>Newer</Button>}
                  <Button onClick={() => changeFilters(NO_FILTERS)}>Clear filters</Button>
                </div>
              }
            >
              No runs match these filters.
            </EmptyState>
          )
          : cursors.length > 0
            ? (
              <EmptyState action={<Button onClick={() => setCursors(cs => cs.slice(0, -1))}>Newer</Button>}>
                No older runs found on this page.
              </EmptyState>
            )
            : <EmptyRunsChecklist />)}

      {pageData && pageData.runs.length > 0 && (
        <>
          <RunList runs={pageData.runs} selected={selected} onSelect={setSelected} />
          <Pager
            page={cursors.length + 1}
            hasPrevious={cursors.length > 0}
            hasNext={Boolean(nextCursor)}
            previousLabel="Newer"
            nextLabel="Older"
            summary={typeof scanned === 'number' ? `Scanned ${scanned.toLocaleString()} run(s)` : undefined}
            onPrevious={() => setCursors(cs => cs.slice(0, -1))}
            onNext={() => { if (nextCursor) setCursors(cs => [...cs, nextCursor]) }}
          />
          {selected ? (
            <RunDetail
              runID={selected}
              run={pageData.runs.find(r => r.run_id === selected) ?? null}
            />
          ) : (
            <EmptyState>Select a run to see its timeline.</EmptyState>
          )}
        </>
      )}
    </Page>
  )
}

function FiltersBar({ filters, onChange }: { filters: Filters; onChange: (f: Filters) => void }) {
  return (
    <FilterBar label="Run filters">
      <Field label="Tenant ID">
        {(control) => <input {...control} type="text" className={inputClass} value={filters.tenant_id} onChange={e => onChange({ ...filters, tenant_id: e.target.value })} />}
      </Field>
      <Field label="Agent ID">
        {(control) => <input {...control} type="text" className={inputClass} value={filters.agent_id} onChange={e => onChange({ ...filters, agent_id: e.target.value })} />}
      </Field>
      <div className="flex flex-col justify-end gap-2">
        <label className="flex items-center gap-2 text-sm text-fg">
          <input
            type="checkbox"
            className={checkboxClass}
            checked={filters.has_unknown_effects}
            onChange={e => onChange({ ...filters, has_unknown_effects: e.target.checked })}
          />
          Only runs with unknown effects
        </label>
        <label className="flex items-center gap-2 text-sm text-fg">
          <input
            type="checkbox"
            className={checkboxClass}
            checked={filters.has_obligations}
            onChange={e => onChange({ ...filters, has_obligations: e.target.checked })}
          />
          Only runs with obligations
        </label>
      </div>
    </FilterBar>
  )
}

function RunList({
  runs, selected, onSelect,
}: { runs: ExecutionRun[]; selected: string | null; onSelect: (id: string) => void }) {
  return (
    <Table caption="Runs">
      <thead>
        <tr>
          <Th>Run</Th>
          <Th>Agent</Th>
          <Th>Status</Th>
          <Th align="right">Effects</Th>
          <Th align="right">Unknown</Th>
          <Th align="right">Obligations</Th>
          <Th align="right">Denials</Th>
        </tr>
      </thead>
      <tbody>
        {runs.map(r => (
          <tr key={r.run_id} className={selected === r.run_id ? 'bg-surface' : ''}>
            <Td>
              <Button variant="link" aria-pressed={selected === r.run_id} onClick={() => onSelect(r.run_id)} className="font-mono text-xs"><span className="sr-only">Run</span>{' '}<ShortId value={r.run_id} head={8} tail={4} /></Button>
            </Td>
            <Td>
              <div className="font-medium">{r.agent_id || 'no agent'}</div>
              <div className="text-xs text-muted">{r.tenant_id || 'no tenant'} · <ShortId value={r.subject} empty="no subject" /></div>
            </Td>
            <Td>
              <div className="flex flex-wrap items-center gap-1">
                <StatusBadge domain="run" status={r.status} />
                {r.compacted && <Badge title={r.compacted_at ? `Compacted ${r.compacted_at}` : 'Compacted'}>archived</Badge>}
              </div>
            </Td>
            <Td numeric>{r.effects_count}</Td>
            <Td numeric>{r.unknown_effects}</Td>
            <Td numeric>{r.obligations}</Td>
            <Td numeric>{r.policy_violations}</Td>
          </tr>
        ))}
      </tbody>
    </Table>
  )
}

function RunDetail({ runID, run }: { runID: string; run: ExecutionRun | null }) {
  const queryClient = useQueryClient()
  const compacted = run?.compacted ?? false
  // Compacted runs are read-only: Tape has zeroed the bulky payloads,
  // and operator actions like Redrive / Compensate cannot meaningfully
  // execute without the original decision/effect bodies. We also skip
  // the live timeline subscription — the events row is gone.
  const { events, live } = useRunTimelineSSE(compacted ? '' : runID)

  const auditQ = useQuery({
    queryKey: ['run-audit', runID],
    queryFn: () => listOperatorAudit(runID),
    refetchInterval: 5_000,
    enabled: !compacted,
  })

  // Effects, obligations and budget charges are separate reads: each section loads and fails on its own.
  // A compacted run's payloads are zeroed, so these routes are not called for it (see archived* below).
  const detailPolling = detailRefetchInterval(run, compacted)
  const effectsQ = useQuery({ queryKey: ['run-effects', runID], queryFn: () => listRunEffects(runID), refetchInterval: detailPolling, enabled: !compacted })
  const obligationsQ = useQuery({ queryKey: ['run-obligations', runID], queryFn: () => listRunObligations(runID), refetchInterval: detailPolling, enabled: !compacted })
  const budgetsQ = useQuery({ queryKey: ['run-budgets', runID], queryFn: () => listRunBudgets(runID), refetchInterval: detailPolling, enabled: !compacted })
  const archivedEffects = compacted ? `Effect detail was archived when this run was compacted. The run summary counts ${run?.effects_count ?? 0} effect(s), ${run?.unknown_effects ?? 0} with unknown outcome.` : null
  const archivedObligations = compacted ? `Obligation detail was archived when this run was compacted. The run summary counts ${run?.obligations ?? 0} obligation(s).` : null
  const archivedBudgets = compacted ? 'Charge detail was archived when this run was compacted. The run summary does not count charges.' : null

  const invalidate = () => {
    queryClient.invalidateQueries({ queryKey: ['run-audit', runID] })
    queryClient.invalidateQueries({ queryKey: ['run-effects', runID] })
    queryClient.invalidateQueries({ queryKey: ['run-obligations', runID] })
    queryClient.invalidateQueries({ queryKey: ['run-budgets', runID] })
    queryClient.invalidateQueries({ queryKey: ['runs'] })
  }

  return (
    <Panel className="space-y-8">
      <Section
        level={3}
        title="Timeline"
        description={<Code>{runID}</Code>}
        actions={live ? <StatusBadge status="live" tone="ok" /> : undefined}
      >
        {compacted ? (
          <Notice tone="unknown" role="note">
            <p className="font-medium">Run archived</p>
            <p>
              Details were compacted on {run?.compacted_at ? <Time value={run.compacted_at} /> : 'an earlier date'}. The audit
              envelope (status, counts, decisions and effects metadata) is preserved, but request and
              response payloads have been zeroed. Operator actions are disabled.
            </p>
          </Notice>
        ) : (
          <OperatorToolbar runID={runID} onActionTaken={invalidate} />
        )}

        {events.length === 0 && !compacted && <EmptyState>No events yet.</EmptyState>}
        {events.length > 0 && (
          <div className="max-h-96 overflow-y-auto rounded-md">
            <Table caption="Run timeline">
              <thead>
                <tr><Th align="right">#</Th><Th>Event</Th><Th>Payload</Th><Th><span className="sr-only">Full payload</span></Th></tr>
              </thead>
              <tbody>
                {events.map(ev => {
                  const s = KIND_STYLE[ev.kind] ?? { tone: 'neutral' as const, label: ev.kind }
                  return (
                    <PayloadRow key={ev.seq} seq={ev.seq} payload={ev.payload_json} columns={4}
                      lead={<>
                        <Td numeric mono>{ev.seq}</Td>
                        <Td>
                          {s.tone === 'neutral' ? <Badge>{s.label}</Badge> : <StatusBadge status={s.label} tone={s.tone} />}
                          {(ev.tool || ev.scope) && <div className="mt-1 whitespace-nowrap text-xs text-muted">{[ev.tool, ev.scope].filter(Boolean).join(' · ')}</div>}
                        </Td>
                      </>}
                    />
                  )
                })}
              </tbody>
            </Table>
          </div>
        )}
      </Section>

      <RunSection title="Effects" label="effects" query={effectsQ} archived={archivedEffects} isEmpty={d => d.effects.length === 0} emptyText="No effects recorded for this run.">
        {d => {
          const unknown = d.effects.filter(e => effectOutcome(e.kind) === UNKNOWN).length
          return <>
            <Table caption="Effects">
              <thead><tr><Th align="right">#</Th><Th>Outcome</Th><Th>Tool</Th><Th>Scope</Th></tr></thead>
              <tbody>
                {d.effects.map(e => {
                  const outcome = effectOutcome(e.kind)
                  return (
                    <tr key={e.seq}>
                      <Td numeric mono>{e.seq}</Td>
                      <Td>{outcome === 'started' ? <Badge>{outcome}</Badge> : <StatusBadge status={outcome} tone={EFFECT_TONE[outcome] ?? 'unknown'} />}</Td>
                      <Td mono>{e.tool || '-'}</Td>
                      <Td muted>{e.scope || '-'}</Td>
                    </tr>
                  )
                })}
              </tbody>
            </Table>
            <p className="text-xs text-muted">
              {d.effects.length} effect(s){unknown > 0 ? `, ${unknown} with unknown outcome` : ''}
            </p>
          </>
        }}
      </RunSection>

      <RunSection title="Obligations" label="obligations" query={obligationsQ} archived={archivedObligations} isEmpty={d => d.obligations.length === 0} emptyText="No obligations recorded for this run.">
        {d => <>
          <Table caption="Obligations">
            <thead><tr><Th align="right">#</Th><Th>Tool</Th><Th>Scope</Th><Th>Payload</Th><Th><span className="sr-only">Full payload</span></Th></tr></thead>
            <tbody>
              {d.obligations.map(e => (
                <PayloadRow key={e.seq} seq={e.seq} payload={e.payload_json} columns={5}
                  lead={<>
                    <Td numeric mono>{e.seq}</Td>
                    <Td mono>{e.tool || '-'}</Td>
                    <Td muted>{e.scope || '-'}</Td>
                  </>}
                />
              ))}
            </tbody>
          </Table>
          <p className="text-xs text-muted">{d.obligations.length} obligation(s)</p>
        </>}
      </RunSection>

      <RunSection title="Budget charges" label="budget charges" query={budgetsQ} archived={archivedBudgets} isEmpty={d => d.budgets.length === 0} emptyText="No budget charges recorded on this run; no total.">
        {d => {
          const charges = d.budgets.map(e => ({
            seq: e.seq,
            usd: chargedUSD(e.payload_json),
            exactObj: parsedEventCost(e.payload_json),
            exact: chargedEventCost(e.payload_json),
          }))
          const knownCharges = charges.filter(c => c.exact !== null || c.usd !== null)
          const unknown = charges.length - knownCharges.length
          const exactSum = sumExactEventCosts(knownCharges.map(c => c.exactObj), knownCharges.length)
          const total = knownCharges.reduce((sum, c) => sum + (c.usd ?? 0), 0)
          const runExact = run ? formatRunReportedCharge(run) : null
          const totalAmount =
            unknown === 0 && charges.length === d.budgets.length && runExact
              ? runExact
              : exactSum ?? formatUSD(total)
          const totalLine = unknown === charges.length
            ? `Total charged: ${UNKNOWN} (${unknown} charge(s) with unknown amount)`
            : unknown > 0
              ? `Total charged: ${totalAmount} (excludes ${unknown} charge(s) with unknown amount)`
              : `Total charged: ${totalAmount}`
          return <>
            <Table caption="Budget charges">
              <thead><tr><Th align="right">#</Th><Th align="right">Amount</Th></tr></thead>
              <tbody>
                {charges.map(c => (
                  <tr key={c.seq}>
                    <Td numeric mono>{c.seq}</Td>
                    <Td numeric>
                      {c.exact === null && c.usd === null
                        ? <StatusBadge status={UNKNOWN} tone="warning" />
                        : <span>{c.exact ?? formatUSD(c.usd!)}</span>}
                    </Td>
                  </tr>
                ))}
              </tbody>
            </Table>
            <p className="text-xs text-muted">{charges.length} charge(s)</p>
            <p className="text-xs font-medium text-fg">{totalLine}</p>
            <p className="text-xs text-muted">Reported charges are reported by Tape, not QuotaPlex settlement.</p>
          </>
        }}
      </RunSection>

      {run && (
        <Section level={3} title="Run summary">
          <DescriptionList items={[
            { term: 'Decisions', detail: run.decisions_count },
            { term: 'Obligations', detail: run.obligations },
            { term: 'Policy denials', detail: run.policy_violations },
            ...budgetSummary(run, budgetsQ.data?.budgets.map(e => chargedUSD(e.payload_json) === null) ?? null),
          ]} />
        </Section>
      )}

      {auditQ.data && auditQ.data.audit.length > 0 && (
        <Section level={3} title="Operator audit">
          <Table caption="Operator audit">
            <thead><tr><Th>Time</Th><Th>Action</Th><Th>Actor</Th><Th>Note</Th></tr></thead>
            <tbody>
              {auditQ.data.audit.map(a => <OperatorAuditRow key={a.id} a={a} />)}
            </tbody>
          </Table>
        </Section>
      )}
    </Panel>
  )
}

// payloadText pretty-prints a JSON payload for reading whole; anything that is not JSON is shown as it is.
function payloadText(payload: string): string {
  try { return JSON.stringify(JSON.parse(payload), null, 2) } catch { return payload }
}

// PayloadRow is a table row whose payload shows on one line ending in an ellipsis, with the full JSON in title.
// "View" opens a row below with the whole payload in a CodeBlock. A block span goes inside the cell because
// truncate does nothing on a td; max-w-0 lets the cell take the room left by the other columns.
function PayloadRow({ seq, payload, lead, columns }: { seq: number; payload?: string; lead: React.ReactNode; columns: number }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <tr>
        {lead}
        <Td mono muted className="w-full max-w-0">
          <span className="block truncate" title={payload || undefined}>{payload}</span>
        </Td>
        <Td align="right">
          {payload && (
            <Button size="sm" variant="link" aria-expanded={open} aria-label={`${open ? 'Hide' : 'View'} payload of event ${seq}`} onClick={() => setOpen(!open)}>
              {open ? 'Hide' : 'View'}
            </Button>
          )}
        </Td>
      </tr>
      {open && payload && (
        <tr>
          <Td colSpan={columns}>
            <CodeBlock copyText={payload} copyLabel="payload" label={`Payload of event ${seq}`} maxHeight="sm">{payloadText(payload)}</CodeBlock>
          </Td>
        </tr>
      )}
    </>
  )
}

// RunSection shows one run-detail list with its own loading, error and empty states, so a failed
// fetch reads as a failure and never as an empty list.
function RunSection<T>({ title, label, query, archived, isEmpty, emptyText, children }: {
  title: string
  label: string
  query: UseQueryResult<T, Error>
  /** Set for a compacted run: the section then says what was archived and never reads the query. */
  archived?: string | null
  isEmpty: (data: T) => boolean
  emptyText: string
  children: (data: T) => React.ReactNode
}) {
  let body: React.ReactNode
  if (archived) {
    body = <p className="text-sm text-fg">{archived}</p>
  } else if (query.isPending) {
    body = <Loading label={`Loading ${label}`} />
  } else if (query.isError) {
    body = <LoadError what={label} error={query.error?.message || 'unknown error'} onRetry={() => void query.refetch()} />
  } else {
    const data = query.data as T
    body = isEmpty(data) ? <EmptyState>{emptyText}</EmptyState> : children(data)
  }
  return <Section level={3} title={title}>{body}</Section>
}

// detailRefetchInterval polls a run's effect, obligation and budget lists every 5 s only while the run can
// still change: never for a compacted run, and not once the run is terminal. The status set is the one
// the models define (ExecutionRunTerminal); failed, stuck and cancelled runs can still be redriven or
// compensated, so they keep polling. A run that is not in the loaded list (null) keeps polling.
export function detailRefetchInterval(run: ExecutionRun | null, compacted: boolean): number | false {
  if (compacted) return false
  return run?.status === 'terminal' ? false : 5_000
}

// Effect outcomes follow `aiplex runs effects`: a missing kind or effect.unknown is unknown, which is
// neither success nor failure, and an unrecognised kind is shown as itself.
const EFFECT_OUTCOMES: Record<string, string> = {
  'effect.begin': 'started',
  'effect.confirmed': 'confirmed',
  'effect.failed': 'failed',
  'effect.duplicate': 'duplicate',
}
function effectOutcome(kind: string): string {
  if (kind === '' || kind === 'effect.unknown') return UNKNOWN
  return EFFECT_OUTCOMES[kind] ?? kind
}

// Exact decimal money or float fallback for Tape-reported charges. Never coerces unknown to zero.
function formatExactCharge(c: ExecutionRun['budget_charged']): string | null {
  if (!c || typeof c.amount !== 'string' || !c.amount.trim() || typeof c.scale !== 'number') return null
  try {
    return `${c.currency || 'USD'} ${formatMoney(c.amount, c.scale)}`
  } catch {
    return null
  }
}

function formatRunReportedCharge(run: ExecutionRun): string | null {
  const exact = formatExactCharge(run.budget_charged)
  if (exact) return exact
  if (typeof run.budget_usd_charged === 'number' && Number.isFinite(run.budget_usd_charged) && run.budget_usd_charged > 0) {
    return formatUSD(run.budget_usd_charged)
  }
  return null
}

// budgetSummary is the run summary's budget row. The server sums only charges with a known amount, so when
// the charge list shows unknown amounts the figure is a lower bound, and with only unknown charges it is unknown.
function budgetSummary(run: ExecutionRun, unknownFlags: boolean[] | null): { term: string; detail: string }[] {
  const unknown = unknownFlags ? unknownFlags.filter(Boolean).length : 0
  const formatted = formatRunReportedCharge(run)
  if (unknownFlags && unknownFlags.length > 0 && unknown === unknownFlags.length) {
    return [
      { term: 'Budget charged', detail: `${UNKNOWN} (${unknown} charge(s) with unknown amount)` },
      { term: 'Charge source', detail: 'reported by Tape, not QuotaPlex settlement' },
    ]
  }
  if (unknown > 0) {
    return [
      { term: 'Budget charged', detail: `at least ${formatted ?? formatUSD(run.budget_usd_charged)} (${unknown} charge(s) unknown)` },
      { term: 'Charge source', detail: 'reported by Tape, not QuotaPlex settlement' },
    ]
  }
  if (formatted) {
    return [
      { term: 'Budget charged', detail: formatted },
      { term: 'Charge source', detail: 'reported by Tape, not QuotaPlex settlement' },
    ]
  }
  return []
}

function parsedEventCost(payload?: string): ExecutionRun['budget_charged'] | null {
  if (!payload) return null
  try {
    const parsed = JSON.parse(payload) as { cost?: ExecutionRun['budget_charged'] } | null
    const c = parsed?.cost
    if (!c || typeof c.amount !== 'string' || !c.amount.trim() || typeof c.scale !== 'number') return null
    return c
  } catch {
    return null
  }
}

function sumExactEventCosts(costs: (ExecutionRun['budget_charged'] | null | undefined)[], expectedCount: number): string | null {
  if (expectedCount === 0) return null
  const present = costs.filter(
    (c): c is NonNullable<ExecutionRun['budget_charged']> & { amount: string } =>
      !!c && typeof c.amount === 'string' && c.amount.trim() !== '',
  )
  if (present.length !== expectedCount) return null
  const currency = present[0].currency || 'USD'
  if (present.some(c => (c.currency || 'USD') !== currency)) return null
  const maxScale = Math.max(...present.map(c => c.scale ?? 0))
  try {
    let total = 0n
    for (const c of present) {
      const shift = BigInt(maxScale - (c.scale ?? 0))
      total += BigInt(c.amount.trim()) * (10n ** shift)
    }
    return `${currency} ${formatMoney(total.toString(), maxScale)}`
  } catch {
    return null
  }
}

// chargedEventCost reads exact cost or usd_charged from a budget event's payload. Null means the amount is unknown, never zero.
function chargedEventCost(payload?: string): string | null {
  if (!payload) return null
  try {
    const parsed = JSON.parse(payload) as { cost?: ExecutionRun['budget_charged']; usd_charged?: unknown } | null
    const exact = formatExactCharge(parsed?.cost)
    if (exact) return exact
    const amount = parsed?.usd_charged
    if (typeof amount === 'number' && Number.isFinite(amount)) return formatUSD(amount)
    return null
  } catch {
    return null
  }
}

function chargedUSD(payload?: string): number | null {
  if (!payload) return null
  try {
    const amount = (JSON.parse(payload) as { usd_charged?: unknown } | null)?.usd_charged
    return typeof amount === 'number' && Number.isFinite(amount) ? amount : null
  } catch {
    return null
  }
}

function OperatorAuditRow({ a }: { a: OperatorAudit }) {
  const note = [a.reason && `(${a.reason})`, a.gate_name && `gate=${a.gate_name}`].filter(Boolean).join(' ')
  return (
    <tr>
      <Td muted><Time value={a.at} /></Td>
      <Td>{a.action}</Td>
      <Td muted>{a.actor}</Td>
      <Td muted>
        {note}
        {a.status === 'failed' && <> <StatusBadge status="failed" tone="denied" /> {a.error}</>}
      </Td>
    </tr>
  )
}

function newIntentKey(runID: string, action: string): string {
  const suffix =
    typeof globalThis.crypto?.randomUUID === 'function'
      ? globalThis.crypto.randomUUID()
      : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
  return `${runID}|${action}|${suffix}`
}

function isDefinitiveActionError(error: unknown): boolean {
  if (!error || typeof error !== 'object') return false
  const status = (error as { status?: unknown }).status
  if (typeof status !== 'number' || !Number.isFinite(status)) return false
  return status >= 400 && status < 500 && status !== 408 && status !== 429
}

// Operator action toolbar. Destructive actions (cancel, compensate) are gated behind a confirmation.
function OperatorToolbar({ runID, onActionTaken }: { runID: string; onActionTaken: () => void }) {
  const queryClient = useQueryClient()
  const [pending, setPending] = useState<string | null>(null)
  const [error, setError] = useState<{ message: string; retry?: () => void } | null>(null)
  const intentKeys = useRef<Map<string, string>>(new Map())
  const capability = useCapability('tape.actions')
  // Health can rule out a missing Tape client; enabling actions also requires current capability evidence.
  const healthQ = useQuery({ queryKey: ['runs-health'], queryFn: getRunsHealth, refetchInterval: 30_000 })
  const unavailableReason = healthQ.data?.operator_actions_available === false
    ? 'Operator actions need Tape; TAPE_URL is not set on the API server.'
    : !capability.allowed ? capability.reason ?? 'Run actions are unavailable.' : undefined
  const [signalForm, setSignalForm] = useState<{ open: boolean; gate: string; resolution: string }>({
    open: false, gate: '', resolution: '',
  })
  const [confirmCompensate, setConfirmCompensate] = useState(false)
  const [cancelForm, setCancelForm] = useState<{ open: boolean; reason: string }>({ open: false, reason: '' })

  const fire = async (label: string, slot: string, action: string, fn: (idempotencyKey: string) => Promise<unknown>) => {
    if (unavailableReason) { setError({ message: unavailableReason }); return }
    const existing = intentKeys.current.get(slot)
    const key = existing ?? newIntentKey(runID, action)
    if (!existing) intentKeys.current.set(slot, key)
    setError(null)
    setPending(label)
    try {
      await fn(key)
      intentKeys.current.delete(slot)
      onActionTaken()
    } catch (ex) {
      const definitive = isDefinitiveActionError(ex)
      if (definitive) {
        intentKeys.current.delete(slot)
      }
      const summary = describeApiError(ex).summary
      setError({
        message: `${label} failed: ${summary}`,
        retry: definitive ? undefined : () => void fire(label, slot, action, fn),
      })
      // A failed action is still recorded in the operator audit: refresh it now instead of at the next poll.
      queryClient.invalidateQueries({ queryKey: ['run-audit', runID] })
    } finally {
      setPending(null)
    }
  }

  const buttons: { label: string; destructive?: boolean; onClick: () => void }[] = [
    { label: 'Redrive',    onClick: () => void fire('Redrive', `${runID}|redrive`, 'redrive', (key) => runRedrive(runID, { idempotencyKey: key })) },
    { label: 'Reconcile',  onClick: () => void fire('Reconcile', `${runID}|reconcile`, 'reconcile', (key) => runReconcile(runID, { idempotencyKey: key })) },
    { label: 'Signal',     onClick: () => setSignalForm({ open: true, gate: '', resolution: '' }) },
    {
      label: 'Cancel run', destructive: true,
      onClick: () => setCancelForm({ open: true, reason: '' }),
    },
    {
      label: 'Compensate', destructive: true,
      onClick: () => setConfirmCompensate(true),
    },
  ]

  return (
    <div className="space-y-3" onKeyDown={e => {
      if (e.key !== 'Escape' || (!cancelForm.open && !signalForm.open)) return
      e.stopPropagation()
      setCancelForm({ open: false, reason: '' })
      setSignalForm({ open: false, gate: '', resolution: '' })
    }}>
      <div className="flex flex-wrap gap-2">
        {buttons.map(b => (
          <Button
            key={b.label}
            size="sm"
            variant={b.destructive ? 'danger' : 'secondary'}
            disabled={!!pending}
            disabledReason={unavailableReason}
            onClick={b.onClick}
          >
            {pending === b.label ? `${b.label}…` : b.label}
          </Button>
        ))}
      </div>
      {/* One visible reason for the whole toolbar; each button also carries it. */}
      {unavailableReason && <p className="text-xs text-muted">{unavailableReason}</p>}
      {error && (
        <Notice tone="denied" role="alert">
          <span>{error.message}</span>
          {error.retry && (
            <>
              {' '}
              <Button size="sm" variant="link" onClick={error.retry}>Retry</Button>
            </>
          )}
        </Notice>
      )}
      {confirmCompensate && (
        <ConfirmAction
          message="Compensate this run? This action affects the live agent."
          confirmLabel="Confirm compensate"
          pending={pending === 'Compensate'}
          pendingLabel="Compensating…"
          disabledReason={unavailableReason}
          onConfirm={() => {
            setConfirmCompensate(false)
            void fire('Compensate', `${runID}|compensate`, 'compensate', (key) => runCompensate(runID, { idempotencyKey: key }))
          }}
          onCancel={() => setConfirmCompensate(false)}
        />
      )}
      {cancelForm.open && (
        <Panel className="space-y-3">
          <Field label="Cancel reason" hint="Optional.">
            {(control) => (
              <input
                {...control}
                className={inputClass}
                value={cancelForm.reason}
                onChange={e => setCancelForm({ open: true, reason: e.target.value })}
              />
            )}
          </Field>
          <div className="flex gap-2">
            <Button
              size="sm"
              variant="danger"
              disabled={!!pending}
              disabledReason={unavailableReason}
              onClick={() => {
                const reason = cancelForm.reason
                void fire('Cancel run', `${runID}|cancel|${reason}`, 'cancel', (key) => runCancel(runID, reason, { idempotencyKey: key }))
                setCancelForm({ open: false, reason: '' })
              }}
            >Send cancel</Button>
            <Button size="sm" onClick={() => setCancelForm({ open: false, reason: '' })}>Keep run</Button>
          </div>
        </Panel>
      )}
      {signalForm.open && (
        <Panel className="space-y-3">
          <Field label="Gate name" hint="Required.">
            {(control) => (
              <input {...control} className={inputClass} value={signalForm.gate} onChange={e => setSignalForm({ ...signalForm, gate: e.target.value })} />
            )}
          </Field>
          <Field label="Resolution JSON" hint={'For example {"approved":true}.'}>
            {(control) => (
              <input {...control} className={inputClass + ' font-mono text-xs'} value={signalForm.resolution} onChange={e => setSignalForm({ ...signalForm, resolution: e.target.value })} />
            )}
          </Field>
          <div className="flex gap-2">
            <Button
              size="sm"
              variant="primary"
              disabled={!!pending}
              disabledReason={unavailableReason ?? (signalForm.gate ? undefined : 'Enter a gate name.')}
              onClick={() => {
                const gate = signalForm.gate
                const resolution = signalForm.resolution
                void fire('Signal', `${runID}|signal|${gate}|${resolution}`, 'signal', (key) => runSignal(runID, gate, resolution, { idempotencyKey: key }))
                setSignalForm({ open: false, gate: '', resolution: '' })
              }}
            >Send signal</Button>
            <Button size="sm" onClick={() => setSignalForm({ open: false, gate: '', resolution: '' })}>Close signal form</Button>
          </div>
        </Panel>
      )}
    </div>
  )
}

function ChecklistRow({ ok, title, body, href }: { ok: boolean | undefined; title: string; body: React.ReactNode; href: string }) {
  return (
    <li>
      <Panel>
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0 space-y-1">
            <p className="text-sm font-medium text-fg">{title}</p>
            <p className="text-sm text-muted">{body}</p>
            {ok !== true && <TextLink href={href}>How to fix</TextLink>}
          </div>
          {ok === undefined ? <StatusBadge status={UNKNOWN} tone="unknown" /> : <StatusBadge status={ok ? 'met' : 'missing'} tone={ok ? 'ok' : 'warning'} />}
        </div>
      </Panel>
    </li>
  )
}

// EmptyRunsChecklist explains what is missing for runs to appear. Each unmet row links to the doc that fixes it.
function EmptyRunsChecklist() {
  const healthQ = useQuery({
    queryKey: ['runs-health'],
    queryFn: getRunsHealth,
    refetchInterval: 30_000,
  })

  // Absent values are unknown (for example, deployment-wide values withheld
  // from a caller confined to one tenant); their rows say so instead of
  // showing zero.
  const tapeCount = healthQ.data?.tape_instances_count
  const ingestKnown = healthQ.data?.last_ingest_at !== undefined
  const tapeOK = tapeCount === undefined ? undefined : tapeCount > 0
  const lastIngest = healthQ.data?.last_ingest_at
  const ingestRecent = !ingestKnown ? undefined : (lastIngest ? Date.now() - new Date(lastIngest).getTime() < 5 * 60 * 1000 : false)
  const hasRuns = healthQ.data?.has_runs

  return (
    <Section
      title="No runs yet"
      description="Three things must be true for runs to appear. The first row not met is what is missing."
    >
      {healthQ.isPending && <Loading label="Loading Tape health" />}
      {healthQ.isError && <LoadError what="Tape health" error={healthQ.error} onRetry={() => void healthQ.refetch()} />}
      {healthQ.data && <ol className="space-y-3">
        <ChecklistRow
          ok={tapeOK}
          title="At least one instance with runtime.engine=tape"
          body={tapeCount === undefined ? 'Unknown: the number of Tape-backed instances is not available to you.' : `${tapeCount} Tape-backed instance(s) deployed.`}
          href={TAPE_GUIDE}
        />
        <ChecklistRow
          ok={ingestRecent}
          title="Tape ingestion seen recently"
          body={
            healthQ.data && !ingestKnown
              ? 'Unknown: the last ingest time is not available to you.'
              : healthQ.data?.last_ingest_at
              ? (new Date(healthQ.data.last_ingest_at).getFullYear() <= 1 ? 'No event has ever been ingested.' : <>Last event at <Time value={healthQ.data.last_ingest_at} />.</>)
              : 'No events ingested yet. Has the AIPlex outbox sink been wired into Tape?'
          }
          href="https://github.com/vamsiramakrishnan/durable-agents/blob/main/tape/docs/integrations/aiplex.md"
        />
        <ChecklistRow
          ok={hasRuns}
          title="At least one run has occurred"
          body="A Tape-backed agent has started at least one durable run."
          href="https://github.com/vamsiramakrishnan/aiplex/blob/main/examples/aiplex-tape-treasury/README.md"
        />
      </ol>}
    </Section>
  )
}
