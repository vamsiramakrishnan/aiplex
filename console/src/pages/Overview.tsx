import { useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { useQueries, useQuery } from '@tanstack/react-query'
import {
  SUBJECT_KINDS,
  firstTabWithRows,
  listAllOverviewAccessPoints,
  listSubjects,
  type SincePreset,
  type SubjectKind,
} from '../api/overview'
import { listTenants } from '../api/tenants'
import { describeApiError } from '../api/errors'
import AccessPointStrip from '../components/AccessPointStrip'
import SubjectDetailPanel from '../components/SubjectDetailPanel'
import SubjectsPanel from '../components/SubjectsPanel'
import { UsageTruncationNotice } from '../components/UsageTruncationNotice'
import { Button, EmptyState, LinkButton, Loading, Notice, Page, PageHeader, Panel, Section, Stat, StatusBadge, Table, Tabs, Td, TextLink, Th, TimeRangeField } from '../components/ui'
import { useAccess } from '../hooks/useAccess'
import { UNKNOWN, countNoun, formatCount, formatTotal, presetSince, sumCounts, sumKnownCounts, toBig, usageSummary, type SummaryGroup } from '../api/usage'
import Home from './Home'

/** The ranges the subjects endpoint accepts: a subset of TIME_PRESETS. The control stays in the header, so a filter panel does not push the summary down. */
const SINCE_PRESETS = ['24h', '7d', '30d'] as const satisfies readonly SincePreset[]

const TAB_LABEL: Record<SubjectKind, string> = { agent: 'Agents', user: 'Users', client: 'Clients' }
const TABS = SUBJECT_KINDS.map((k) => ({ id: k, label: TAB_LABEL[k] }))

function sumUsdStrings(values: readonly (string | undefined)[]): string | null {
  const valid = values.filter((v): v is string => typeof v === 'string' && /^-?\d+(?:\.\d+)?$/.test(v.trim()))
  if (valid.length === 0) return null
  const scale = valid.reduce((m, v) => {
    const dot = v.indexOf('.')
    return dot === -1 ? m : Math.max(m, v.length - dot - 1)
  }, 0)
  let total = 0n
  for (const v of valid) {
    const neg = v.startsWith('-')
    const [w, f = ''] = (neg ? v.slice(1) : v).split('.')
    const scaled = BigInt(w + f.padEnd(scale, '0'))
    total += neg ? -scaled : scaled
  }
  if (scale === 0) return total.toString()
  const neg = total < 0n
  const digits = (neg ? -total : total).toString().padStart(scale + 1, '0')
  const cut = digits.length - scale
  return `${neg ? '-' : ''}${digits.slice(0, cut)}.${digits.slice(cut)}`
}

function tierText(v: string | undefined): string {
  if (v === 'included_pool') return '1P included pool'
  if (v === '1p_payg') return '1P PAYG'
  if (v === '3p_payg') return '3P PAYG'
  return v || UNKNOWN
}

function loopText(v: string | undefined): string {
  if (v === 'inner_loop') return 'Inner loop'
  if (v === 'outer_loop') return 'Outer loop'
  return v || UNKNOWN
}

function originText(v: string | undefined): string {
  if (v === 'human') return 'Human'
  if (v === 'agent') return 'Agent'
  return v || UNKNOWN
}

function FinOpsGroupPanel({
  title,
  caption,
  groups,
  keyReader,
}: {
  title: string
  caption: string
  groups: SummaryGroup[]
  keyReader: (g: SummaryGroup) => string
}) {
  return (
    <Section level={3} title={title}>
      {groups.length === 0 ? (
        <EmptyState>No usage recorded in this window.</EmptyState>
      ) : (
        <Table caption={caption}>
          <thead>
            <tr>
              <Th>Dimension</Th>
              <Th align="right">Requests</Th>
              <Th align="right">Ledger cost</Th>
              <Th align="right">Gross / net USD</Th>
            </tr>
          </thead>
          <tbody>
            {groups.map((g, i) => {
              const unkGross = toBig(g.unknown_gross_cost_records ?? 0)
              const unkNet = toBig(g.unknown_net_cost_records ?? 0)
              const maxUnk = unkGross > unkNet ? unkGross : unkNet
              const grossNetText =
                g.gross_cost_usd || g.net_cost_usd
                  ? `${g.gross_cost_usd ? `USD ${g.gross_cost_usd}` : UNKNOWN} / ${g.net_cost_usd ? `USD ${g.net_cost_usd}` : UNKNOWN}${maxUnk > 0n ? ` (+ ${formatCount(maxUnk.toString())} unknown)` : ''}`
                  : maxUnk > 0n
                    ? `${UNKNOWN} (${formatCount(maxUnk.toString())} unknown)`
                    : UNKNOWN
              return (
                <tr key={i}>
                  <Td>{keyReader(g)}</Td>
                  <Td numeric mono>{formatCount(g.requests)}</Td>
                  <Td numeric mono>{g.cost.length > 0 ? g.cost.map(formatTotal).join(', ') : UNKNOWN}</Td>
                  <Td numeric mono>{grossNetText}</Td>
                </tr>
              )
            })}
          </tbody>
        </Table>
      )}
    </Section>
  )
}

/** Landing page: callers, access points, quota coverage and recorded usage for operators; FinOps summary for finops_viewer; the reduced Home for everyone else. */
export default function Overview() {
  const access = useAccess()
  if (access.isOperator) return <OperatorOverview />
  if (access.isFinOpsViewer) return <FinOpsOverview />
  return <Home />
}

function FinOpsOverview() {
  const [since, setSince] = useState<SincePreset>('24h')
  const sinceIso = presetSince(since)
  const totalsQuery = useQuery({
    queryKey: ['finops-overview-totals', since],
    queryFn: () => usageSummary({ since: sinceIso }, []),
    retry: false,
  })
  const tierQuery = useQuery({
    queryKey: ['finops-overview-tier', since],
    queryFn: () => usageSummary({ since: sinceIso }, ['billing_tier']),
    retry: false,
  })
  const loopQuery = useQuery({
    queryKey: ['finops-overview-loop', since],
    queryFn: () => usageSummary({ since: sinceIso }, ['workflow_loop']),
    retry: false,
  })
  const originQuery = useQuery({
    queryKey: ['finops-overview-origin', since],
    queryFn: () => usageSummary({ since: sinceIso }, ['actor_origin']),
    retry: false,
  })

  const groups = totalsQuery.data?.groups ?? []
  const requests = sumKnownCounts(groups.map((g) => g.requests))
  const grossUsd = sumUsdStrings(groups.map((g) => g.gross_cost_usd))
  const netUsd = sumUsdStrings(groups.map((g) => g.net_cost_usd))
  const unknownGross = sumCounts(groups.map((g) => g.unknown_gross_cost_records))
  const unknownNet = sumCounts(groups.map((g) => g.unknown_net_cost_records))
  const hasProd = groups.some((g) => g.productivity !== undefined)
  const accepted = sumCounts(groups.map((g) => g.productivity?.tool_calls_accepted))
  const prEvents = sumCounts(groups.map((g) => g.productivity?.pr_correlated_events))

  return (
    <Page>
      <PageHeader
        title="Overview"
        description="Masked tenant FinOps usage overview: billing tiers, inner vs outer loops, human vs agent traffic, and contracted spend."
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <TimeRangeField className="w-40" value={since} onChange={(v) => setSince(v as SincePreset)} presets={SINCE_PRESETS} />
            <LinkButton to="/usage" variant="primary">Open FinOps usage & export</LinkButton>
            <LinkButton to="/me">My quotas</LinkButton>
          </div>
        }
      />

      <section aria-label="FinOps summary" className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Stat
          label={`Requests (${since})`}
          value={totalsQuery.isPending ? '—' : totalsQuery.isError || !requests.known ? UNKNOWN : formatCount(requests.total.toString())}
        />
        <Stat
          label="Gross cost (USD)"
          value={totalsQuery.isPending ? '—' : grossUsd !== null ? `USD ${grossUsd}` : UNKNOWN}
          detail={unknownGross > 0n ? `${countNoun(unknownGross.toString(), 'record')} unknown` : undefined}
        />
        <Stat
          label="Net contracted cost (USD)"
          value={totalsQuery.isPending ? '—' : netUsd !== null ? `USD ${netUsd}` : UNKNOWN}
          detail={unknownNet > 0n ? `${countNoun(unknownNet.toString(), 'record')} unknown` : undefined}
        />
        <Stat
          label="Productivity"
          value={totalsQuery.isPending ? '—' : hasProd ? `${formatCount(accepted.toString())} accepted` : '—'}
          detail={hasProd ? `${formatCount(prEvents.toString())} PR events` : 'No productivity events recorded'}
        />
      </section>

      {totalsQuery.isSuccess && (
        <UsageTruncationNotice
          truncated={totalsQuery.data.truncated}
          recordsScanned={totalsQuery.data.records_scanned}
          completeness={totalsQuery.data.completeness}
          excludedCorrelatedReported={totalsQuery.data.excluded_correlated_reported}
          notes={totalsQuery.data.notes}
          subject="Usage"
        />
      )}

      {totalsQuery.isError && (
        <Notice tone="denied" role="alert">Could not load FinOps summary: {describeApiError(totalsQuery.error).summary}</Notice>
      )}

      <div className="grid gap-6 lg:grid-cols-3">
        <Panel>
          {tierQuery.isPending ? <Loading label="Loading billing tiers" /> : tierQuery.isError ? <Notice tone="denied">{describeApiError(tierQuery.error).summary}</Notice> : (
            <FinOpsGroupPanel
              title="Billing tier spend"
              caption="Spend by billing tier"
              groups={tierQuery.data?.groups ?? []}
              keyReader={(g) => tierText(g.key.billing_tier)}
            />
          )}
        </Panel>
        <Panel>
          {loopQuery.isPending ? <Loading label="Loading workflow loops" /> : loopQuery.isError ? <Notice tone="denied">{describeApiError(loopQuery.error).summary}</Notice> : (
            <FinOpsGroupPanel
              title="Workflow loops"
              caption="Spend by workflow loop"
              groups={loopQuery.data?.groups ?? []}
              keyReader={(g) => loopText(g.key.workflow_loop)}
            />
          )}
        </Panel>
        <Panel>
          {originQuery.isPending ? <Loading label="Loading actor origins" /> : originQuery.isError ? <Notice tone="denied">{describeApiError(originQuery.error).summary}</Notice> : (
            <FinOpsGroupPanel
              title="Human vs agent"
              caption="Spend by actor origin"
              groups={originQuery.data?.groups ?? []}
              keyReader={(g) => originText(g.key.actor_origin)}
            />
          )}
        </Panel>
      </div>
    </Page>
  )
}

function OperatorOverview() {
  const access = useAccess()
  const [chosen, setChosen] = useState<SubjectKind | null>(null)
  const [since, setSince] = useState<SincePreset>('24h')
  const [showFinOps, setShowFinOps] = useState(false)

  // Open on the first tab that has rows (Users, Agents, Clients). The queries
  // share their cache keys with SubjectsPanel, so the chosen tab renders from
  // cache; until they answer the panel says it is loading rather than flashing
  // an empty tab. A failed query counts as no rows; the tab shows its own error.
  const probes = useQueries({
    queries: SUBJECT_KINDS.map((k) => ({
      queryKey: ['overview-subjects', k, since, ''],
      queryFn: () => listSubjects(k, since, ''),
      retry: false,
    })),
  })
  const counts = Object.fromEntries(
    SUBJECT_KINDS.map((k, i) => [k, probes[i].isError ? 0 : probes[i].data?.subjects.length]),
  ) as Partial<Record<SubjectKind, number | undefined>>
  // What the summary shows: a list that failed is unknown, one still loading is not shown yet.
  const shownCount = (k: SubjectKind): string => {
    const p = probes[SUBJECT_KINDS.indexOf(k)]
    return p.isError ? UNKNOWN : p.data ? String(p.data.subjects.length) : '—'
  }

  const apOverviewQuery = useQuery({
    queryKey: ['overview-access-point-list'],
    queryFn: listAllOverviewAccessPoints,
    retry: false,
  })

  const tenantsQuery = useQuery({
    queryKey: ['overview-tenants-fleet'],
    queryFn: listTenants,
    enabled: access.isAdmin && access.isDeploymentScoped && access.tenancyMode === 'multi',
    retry: false,
  })

  // Decide once per range: the chosen tab's own query refetching must not flip the answer back to "loading".
  const decided = useRef<{ since: string; kind: SubjectKind } | null>(null)
  const computed = firstTabWithRows(counts)
  if (computed && decided.current?.since !== since) decided.current = { since, kind: computed }
  const kind: SubjectKind | null = chosen ?? (decided.current?.since === since ? decided.current.kind : null)
  const [open, setOpen] = useState<{ kind: SubjectKind; id: string } | null>(null)

  // Traffic, denials, errors and unpriced records come from one ledger summary for the window. Summing the
  // agent, user and client lists would count a request that appears in more than one list more than once.
  const summary = useQuery({
    queryKey: ['overview-usage-summary', since],
    queryFn: () => usageSummary({ since: presetSince(since) }, []),
    retry: false,
  })

  const finopsTierQuery = useQuery({
    queryKey: ['overview-finops-tier', since],
    queryFn: () => usageSummary({ since: presetSince(since) }, ['billing_tier']),
    enabled: showFinOps,
    retry: false,
  })
  const finopsLoopQuery = useQuery({
    queryKey: ['overview-finops-loop', since],
    queryFn: () => usageSummary({ since: presetSince(since) }, ['workflow_loop']),
    enabled: showFinOps,
    retry: false,
  })
  const finopsOriginQuery = useQuery({
    queryKey: ['overview-finops-origin', since],
    queryFn: () => usageSummary({ since: presetSince(since) }, ['actor_origin']),
    enabled: showFinOps,
    retry: false,
  })

  const groups = summary.data?.groups ?? []
  const probesReady = probes.every((p) => !p.isLoading)
  const listsPaged = probes.some((p) => !!p.data?.next_cursor)
  const totalCallers = probes.flatMap((p) => p.data?.subjects ?? []).length
  const totalRequests = sumKnownCounts(groups.map((g) => g.requests))
  const totalRecords = sumKnownCounts(groups.map((g) => g.records))
  const totalDenied = sumKnownCounts(groups.map((g) => g.denied))
  const totalErrors = sumKnownCounts(groups.map((g) => g.errors))
  const unpricedRecords = sumKnownCounts(groups.map((g) => g.unknown_cost_records))
  const usageError = summary.isError ? describeApiError(summary.error).summary : null

  const unknownGross = sumCounts(groups.map((g) => g.unknown_gross_cost_records))
  const unknownNet = sumCounts(groups.map((g) => g.unknown_net_cost_records))
  const maxUnknownContracted = unknownGross > unknownNet ? unknownGross : unknownNet
  const hasContractedCost =
    groups.some((g) => g.gross_cost_usd !== undefined || g.net_cost_usd !== undefined) ||
    unknownGross > 0n ||
    unknownNet > 0n
  const grossTotal = sumUsdStrings(groups.map((g) => g.gross_cost_usd))
  const netTotal = sumUsdStrings(groups.map((g) => g.net_cost_usd))
  const hasProd = groups.some((g) => g.productivity !== undefined)
  const prodAccepted = sumCounts(groups.map((g) => g.productivity?.tool_calls_accepted))
  const prodPr = sumCounts(groups.map((g) => g.productivity?.pr_correlated_events))

  const apRows = apOverviewQuery.data ?? []
  const uncoveredAPs = apRows.filter((r) => r.quota_coverage?.state === 'uncovered')
  const coveredAPs = apRows.filter((r) => r.quota_coverage?.state === 'covered')
  const unknownAPs = apRows.filter((r) => r.quota_coverage?.state === 'unknown' || !r.quota_coverage)
  const noQuotaAPs = apRows.filter((r) => r.quota_coverage?.state === 'not_required')

  const attentionItems: Array<{ tone: 'warning' | 'denied'; text: string; to: string; cta: string }> = []
  if (uncoveredAPs.length > 0) {
    attentionItems.push({
      tone: 'warning',
      text: `${uncoveredAPs.length} access point${uncoveredAPs.length === 1 ? '' : 's'} without active quota coverage (${uncoveredAPs.slice(0, 3).map((a) => a.id).join(', ')}).`,
      to: '/access-points',
      cta: 'Review coverage',
    })
  }
  if (unknownAPs.length > 0) {
    attentionItems.push({
      tone: 'warning',
      text: `${countNoun(unknownAPs.length, 'access point')} ${unknownAPs.length === 1 ? 'has' : 'have'} unknown quota coverage; requests through ${unknownAPs.length === 1 ? 'it' : 'them'} may be rejected (${unknownAPs.slice(0, 3).map((a) => a.id).join(', ')}).`,
      to: '/access-points',
      cta: 'Review coverage',
    })
  }
  if (summary.isSuccess && totalDenied.known && totalDenied.total > 0n) {
    attentionItems.push({
      tone: 'denied',
      text: `${countNoun(totalDenied.total.toString(), 'request')} denied in this window.`,
      to: `/usage?status=denied&since=${since}`,
      cta: 'Show denied requests',
    })
  }

  return (
    <Page>
      <PageHeader
        title="Overview"
        description="Callers, access points, quota coverage and recorded usage for this deployment."
        actions={
          <TimeRangeField className="w-40" value={since} onChange={(v) => setSince(v as SincePreset)} presets={SINCE_PRESETS} />
        }
      />

      <section aria-label="Summary" className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Stat
          label="Tracked callers"
          value={probesReady ? `${formatCount(totalCallers)}${listsPaged ? '+' : ''}` : '—'}
          detail={`${shownCount('agent')} ${shownCount('agent') === '1' ? 'agent' : 'agents'} · ${shownCount('user')} ${shownCount('user') === '1' ? 'user' : 'users'} · ${shownCount('client')} ${shownCount('client') === '1' ? 'client' : 'clients'}${listsPaged ? '. Counts cover the first page of each list.' : ''}`}
        />
        <Stat
          label="Access points"
          value={apOverviewQuery.isLoading ? '—' : apOverviewQuery.isError ? UNKNOWN : apRows.length}
          detail={apOverviewQuery.isSuccess
            ? [`${coveredAPs.length} covered`, `${uncoveredAPs.length} uncovered`, ...(noQuotaAPs.length > 0 ? [`${noQuotaAPs.length} need no quota`] : []), ...(unknownAPs.length > 0 ? [`${unknownAPs.length} unknown`] : [])].join(' · ')
            : undefined}
        />
        <Stat
          label={`Requests (${since})`}
          value={summary.isPending ? '—' : summary.isError || !totalRequests.known ? UNKNOWN : formatCount(totalRequests.total.toString())}
          detail={summary.isSuccess
            ? `${totalDenied.known ? formatCount(totalDenied.total.toString()) : UNKNOWN} denied · ${totalErrors.known ? formatCount(totalErrors.total.toString()) : UNKNOWN} errors${summary.data.truncated ? ' · partial: lower bound (truncated)' : ''}`
            : usageError ? `Could not load usage: ${usageError}` : undefined}
        />
        <Stat
          label="Unpriced records"
          value={summary.isPending ? '—' : summary.isError || !unpricedRecords.known ? UNKNOWN : formatCount(unpricedRecords.total.toString())}
          detail={summary.isSuccess ? (unpricedRecords.known && unpricedRecords.total === 0n ? 'All records priced' : <>of {totalRecords.known ? countNoun(totalRecords.total.toString(), 'record') : `${UNKNOWN} records`} in this window. <TextLink to="/usage#model-prices">Import prices</TextLink></>) : undefined}
        />
      </section>

      {summary.isSuccess && (hasContractedCost || hasProd) && (
        <section aria-label="FinOps summary" className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {hasContractedCost && (
            <Stat
              label="Contracted cost (USD)"
              lines={[
                `Gross: ${grossTotal !== null ? `USD ${grossTotal}` : UNKNOWN}`,
                `Net: ${netTotal !== null ? `USD ${netTotal}` : UNKNOWN}`,
              ]}
              detail={
                maxUnknownContracted > 0n
                  ? `${countNoun(maxUnknownContracted.toString(), 'record')} with unknown contracted USD cost`
                  : undefined
              }
            />
          )}
          {hasProd && (
            <Stat
              label="Productivity"
              value={`${formatCount(prodAccepted.toString())} accepted`}
              detail={`${formatCount(prodPr.toString())} PR events`}
            />
          )}
        </section>
      )}

      {summary.isSuccess && (
        <UsageTruncationNotice
          truncated={summary.data.truncated}
          recordsScanned={summary.data.records_scanned}
          completeness={summary.data.completeness}
          excludedCorrelatedReported={summary.data.excluded_correlated_reported}
          notes={summary.data.notes}
          subject="Usage"
        />
      )}

      {attentionItems.length > 0 && (
        <section aria-label="Needs attention" className="space-y-2">
          {attentionItems.map((item) => (
            <Notice key={item.text} tone={item.tone} className="flex flex-wrap items-center justify-between gap-2">
              <span>{item.text}</span>
              <TextLink to={item.to} tone="inherit" className="shrink-0">{item.cta}</TextLink>
            </Notice>
          ))}
        </section>
      )}

      <Section
        title="FinOps breakdown"
        description="View 1P included pool vs PAYG, inner vs outer loop, and human vs agent traffic."
        actions={
          <>
            <Button size="sm" onClick={() => setShowFinOps((v) => !v)}>
              {showFinOps ? 'Hide FinOps breakdown' : 'Show FinOps breakdown'}
            </Button>
            <LinkButton size="sm" to="/usage">Open FinOps usage & export</LinkButton>
          </>
        }
      >
        {showFinOps && (
          <div className="grid gap-4 lg:grid-cols-3">
            <Panel>
              {finopsTierQuery.isPending ? <Loading label="Loading billing tiers" /> : (
                <FinOpsGroupPanel title="Billing tier spend" caption="Billing tiers" groups={finopsTierQuery.data?.groups ?? []} keyReader={(g) => tierText(g.key.billing_tier)} />
              )}
            </Panel>
            <Panel>
              {finopsLoopQuery.isPending ? <Loading label="Loading workflow loops" /> : (
                <FinOpsGroupPanel title="Workflow loops" caption="Workflow loops" groups={finopsLoopQuery.data?.groups ?? []} keyReader={(g) => loopText(g.key.workflow_loop)} />
              )}
            </Panel>
            <Panel>
              {finopsOriginQuery.isPending ? <Loading label="Loading actor origins" /> : (
                <FinOpsGroupPanel title="Human vs agent" caption="Actor origins" groups={finopsOriginQuery.data?.groups ?? []} keyReader={(g) => originText(g.key.actor_origin)} />
              )}
            </Panel>
          </div>
        )}
      </Section>

      {tenantsQuery.data && tenantsQuery.data.tenants.length > 1 && (
        <Section
          title="Tenants"
          description={`${tenantsQuery.data.tenants.length} registered tenants and their traffic in the last 24 hours across this deployment.`}
          actions={<LinkButton to="/tenants" variant="link">Manage tenants</LinkButton>}
        >
          <ul className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
            {tenantsQuery.data.tenants.slice(0, 8).map((t) => (
              <li key={t.id}>
                <Link to="/tenants" className="block rounded-md border border-line p-3 hover:bg-surface">
                  <div className="flex items-center justify-between gap-2">
                    <span className="truncate text-sm font-medium text-fg">{t.spec.display_name || t.id}</span>
                    <StatusBadge status={t.spec.status || 'active'} />
                  </div>
                  <p className="mt-1 truncate font-mono text-xs text-muted" title={t.id}>{t.id} · {t.spec.isolation_tier}</p>
                  <p className="mt-2 text-xs text-muted tabular-nums">
                    {countNoun(t.counts.access_points, 'access point')} · {t.usage_24h ? `${formatCount(t.usage_24h.requests)} requests in 24 hours` : `requests ${UNKNOWN}`}
                  </p>
                </Link>
              </li>
            ))}
          </ul>
        </Section>
      )}

      <Section title="Callers">
        {kind === null ? <Loading label="Loading callers…" /> : (
          <Tabs label="Caller kind" items={TABS} value={kind} onChange={(k) => { setChosen(k); setOpen(null) }}>
            <div className="space-y-4">
              <SubjectsPanel kind={kind} since={since} onOpen={(s) => setOpen({ kind: s.kind, id: s.id })} />
              {open && <SubjectDetailPanel key={`${open.kind}:${open.id}`} kind={open.kind} id={open.id} since={since} onClose={() => setOpen(null)} />}
            </div>
          </Tabs>
        )}
      </Section>

      <AccessPointStrip />
    </Page>
  )
}
