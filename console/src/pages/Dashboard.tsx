import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useSSE } from '../hooks/useSSE'
import { authenticatedRequest } from '../api/client'
import { Badge, Button, EmptyState, Loading, ModuleName, Notice, Page, PageHeader, Section, Stat, StatusBadge, Table, Td, Th, Time } from '../components/ui'
import { UsageHeadline } from '../components/UsageSummaryTable'
import { formatTime } from '../lib/format'
import { presetSince, sumCounts, formatCount, usageSummary, UNKNOWN } from '../api/usage'

/** A field the server did not send is unknown, never zero. */
interface DashboardStats {
  total_instances?: number | null
  running_instances?: number | null
  registered_agents?: number | null
  active_planes?: number | null
  mcplex_instances?: number | null
  a2aplex_instances?: number | null
  llmplex_instances?: number | null
  skillsplex_instances?: number | null
  /** null = unknown or unavailable, never zero (see usage_source). */
  daily_cost_usd?: number | null
  daily_tokens?: number | null
  daily_requests?: number | null
  tool_calls_24h?: number | null
  usage_source?: string
  a2a_delegations_24h?: number | null
  policy_denials_24h?: number | null
}

interface PolicyDenial {
  id: string
  timestamp: string
  plane: string
  agent_id: string
  action: string
  scope: string
  reason: string
}

const getStats = () => authenticatedRequest<DashboardStats>('/api/v1/dashboard/stats')
const getDenials = () => authenticatedRequest<PolicyDenial[]>('/api/v1/dashboard/denials')

export default function Dashboard() {
  // Real-time SSE stats (5s updates)
  const sseStats = useSSE(true)

  // Fallback polling query (1 minute interval in case SSE disconnects)
  const statsQuery = useQuery({ queryKey: ['dashboard-stats'], queryFn: getStats, refetchInterval: 60000 })
  const denials = useQuery({ queryKey: ['dashboard-denials'], queryFn: getDenials })
  // Requests, tokens and cost come from the usage ledger (what `aiplex usage summary` shows),
  // not from the deployed-instance counters the dashboard endpoints report.
  const since = useMemo(() => presetSince('24h'), [])
  const ledger = useQuery({ queryKey: ['dashboard-ledger', since], queryFn: () => usageSummary({ since }, []), refetchInterval: 60000 })

  // The live stream carries instance counts only; every other figure keeps the polled value.
  // A null in the stream means the server could not read that figure: keep the polled value.
  const live = <T,>(streamed: T | null | undefined, polled: T | null | undefined) => streamed ?? polled
  const s: DashboardStats = { ...statsQuery.data, ...(sseStats ? {
    total_instances: live(sseStats.total_instances, statsQuery.data?.total_instances),
    running_instances: live(sseStats.running, statsQuery.data?.running_instances),
    registered_agents: live(sseStats.agents, statsQuery.data?.registered_agents),
    skillsplex_instances: live(sseStats.skillsplex, statsQuery.data?.skillsplex_instances),
    mcplex_instances: live(sseStats.mcplex, statsQuery.data?.mcplex_instances),
    a2aplex_instances: live(sseStats.a2aplex, statsQuery.data?.a2aplex_instances),
    llmplex_instances: live(sseStats.llmplex, statsQuery.data?.llmplex_instances),
    a2a_delegations_24h: live(sseStats.delegations, statsQuery.data?.a2a_delegations_24h),
  } : {}) }
  const groups = ledger.data?.groups ?? []
  const denied = sumCounts(groups.map(g => g.denied))
  // A failed refresh keeps the last good data; it is shown, labelled with when it was fetched (see FailedRefresh).
  const ledgerKnown = !!ledger.data
  const deniedCount = ledgerKnown ? formatCount(denied.toString()) : UNKNOWN
  // In navigation order, the same as the sidebar.
  const modules: Array<{ name: string; count: number | null | undefined }> = [
    { name: 'a2aplex', count: s.a2aplex_instances },
    { name: 'llmplex', count: s.llmplex_instances },
    { name: 'mcplex', count: s.mcplex_instances },
    { name: 'skillsplex', count: s.skillsplex_instances },
  ]

  return (
    <Page>
      <PageHeader title="Dashboard" description="Deployed instances, usage ledger figures for the last 24 hours and recent policy denials." />

      {statsQuery.isError && <FailedRefresh what="dashboard stats" error={statsQuery.error as Error} hasData={!!statsQuery.data} updatedAt={statsQuery.dataUpdatedAt} onRetry={() => void statsQuery.refetch()} />}
      {ledger.isError && <FailedRefresh what="usage ledger figures" error={ledger.error as Error} hasData={!!ledger.data} updatedAt={ledger.dataUpdatedAt} onRetry={() => void ledger.refetch()} />}

      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        <Stat label="Total instances" value={s.total_instances ?? UNKNOWN} />
        <Stat label="Running" value={s.running_instances ?? UNKNOWN} />
        <Stat label="Registered agents" value={s.registered_agents ?? UNKNOWN} />
        <Stat label="A2A delegations (all time)" value={formatCount(s.a2a_delegations_24h)} detail="Every delegation recorded, not a 24-hour count" />
      </div>

      <Section title="Instances by module">
        <Table caption="Instances by module">
          <thead><tr><Th>Module</Th><Th align="right">Instances</Th></tr></thead>
          <tbody>
            {modules.map(m => (
              <tr key={m.name}>
                <Td><ModuleName module={m.name} /></Td>
                <Td numeric>{m.count ?? UNKNOWN}</Td>
              </tr>
            ))}
          </tbody>
        </Table>
      </Section>

      <Section title="Last 24 hours" description="From the usage ledger. Cost is shown with its basis, estimated or settled; unknown means the ledger holds no figure.">
        <div className="grid gap-4 lg:grid-cols-4">
          <div className="lg:col-span-3">
            {ledgerKnown
              ? <UsageHeadline groups={groups} label="Usage in the last 24 hours" />
              : <div className="grid gap-4 md:grid-cols-3">
                  <Stat label="Requests" value={UNKNOWN} />
                  <Stat label="Tokens" value={UNKNOWN} />
                  <Stat label="Cost (per currency and basis)" value={UNKNOWN} detail={ledger.isError ? 'usage ledger unavailable' : undefined} />
                </div>}
          </div>
          <Stat label="Denied requests" value={deniedCount} />
        </div>
      </Section>

      <Section title="Recent policy denials" description="The latest denials of any age, newest first.">
        <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
          <Stat label="Policy denials (24h)" value={formatCount(s.policy_denials_24h)} detail="From the registry, not the usage ledger" />
        </div>
        {denials.isError && <FailedRefresh what="policy denials" error={denials.error as Error} hasData={!!denials.data} updatedAt={denials.dataUpdatedAt} onRetry={() => void denials.refetch()} />}
        {denials.isError && !denials.data ? null : denials.isPending ? (
          <Loading label="Loading policy denials" />
        ) : denials.data && denials.data.length > 0 ? (
          <Table caption="Recent policy denials">
            <thead>
              <tr><Th>Time</Th><Th>Module</Th><Th>Agent</Th><Th>Action</Th><Th>Reason</Th></tr>
            </thead>
            <tbody>
              {denials.data.map((d) => (
                <tr key={d.id}>
                  <Td muted><Time value={d.timestamp} /></Td>
                  <Td><Badge>{d.plane}</Badge></Td>
                  <Td mono>{d.agent_id}</Td>
                  <Td mono>{d.action}</Td>
                  <Td><StatusBadge status={d.reason} tone="denied" /></Td>
                </tr>
              ))}
            </tbody>
          </Table>
        ) : (
          <EmptyState>No policy denials recorded.</EmptyState>
        )}
      </Section>
    </Page>
  )
}

/** Says what is true after a failed fetch: nothing was ever loaded (figures are unknown), or the figures shown are from the last good refresh. */
function FailedRefresh({ what, error, hasData, updatedAt, onRetry }: { what: string; error: Error; hasData: boolean; updatedAt: number; onRetry: () => void }) {
  return (
    <Notice tone="denied" role="alert">
      {hasData
        ? `The latest refresh of ${what} failed (${error.message}). The figures shown are from the last successful refresh at ${formatTime(new Date(updatedAt).toISOString())}.`
        : `Could not load ${what}: ${error.message}. Figures that depend on them are shown as unknown.`}
      {' '}<Button variant="link" onClick={onRetry}>Retry</Button>
    </Notice>
  )
}
