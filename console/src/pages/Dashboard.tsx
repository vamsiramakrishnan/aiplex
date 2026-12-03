import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useSSE } from '../hooks/useSSE'
import { authenticatedRequest } from '../api/client'
import { Badge, Button, EmptyState, Loading, Notice, Page, PageHeader, Section, Stat, StatusBadge, Table, Td, Th } from '../components/ui'
import { presetSince, sumCosts, sumCounts, tokenHeadline, formatTotal, formatCount, usageSummary, UNKNOWN } from '../api/usage'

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
  const s: DashboardStats = { ...statsQuery.data, ...(sseStats ? {
    total_instances: sseStats.total_instances,
    running_instances: sseStats.running,
    registered_agents: sseStats.agents,
    ...(sseStats.skillsplex != null ? { active_planes: [sseStats.mcplex, sseStats.a2aplex, sseStats.llmplex, sseStats.skillsplex].filter(n => n > 0).length, skillsplex_instances: sseStats.skillsplex } : {}),
    mcplex_instances: sseStats.mcplex,
    a2aplex_instances: sseStats.a2aplex,
    llmplex_instances: sseStats.llmplex,
    a2a_delegations_24h: sseStats.delegations,
  } : {}) }
  const groups = ledger.data?.groups ?? []
  const requests = sumCounts(groups.map(g => g.requests))
  const denied = sumCounts(groups.map(g => g.denied))
  const input = tokenHeadline(groups, 'input_tokens')
  const output = tokenHeadline(groups, 'output_tokens')
  const costs = sumCosts(groups)
  const tokenTotal = input.total + output.total
  // A failed refresh keeps the last good data; it is shown, labelled with when it was fetched (see FailedRefresh).
  const ledgerKnown = !!ledger.data

  const spend = !ledger.data
    ? <>{UNKNOWN}{ledger.isError && <span className="block text-xs font-normal text-muted">usage ledger unavailable</span>}</>
    : costs.length === 0 ? (groups.length ? UNKNOWN : '0')
    : costs.map(c => <span key={`${c.currency}-${c.basis}`} className="block">{formatTotal(c)} <span className="text-xs font-normal text-muted">{c.basis}</span></span>)
  const tokens = !ledgerKnown ? UNKNOWN : input.reported || output.reported ? formatCount(tokenTotal.toString()) : groups.length ? UNKNOWN : '0'
  const deniedCount = ledgerKnown ? formatCount(denied.toString()) : UNKNOWN
  const modules: Array<{ label: string; dot: string; count: number | null | undefined }> = [
    { label: 'MCPlex', dot: 'bg-module-mcplex', count: s.mcplex_instances },
    { label: 'A2APlex', dot: 'bg-module-a2aplex', count: s.a2aplex_instances },
    { label: 'LLMPlex', dot: 'bg-module-llmplex', count: s.llmplex_instances },
    { label: 'SkillsPlex', dot: 'bg-module-skillsplex', count: s.skillsplex_instances },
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
              <tr key={m.label}>
                <Td><span className="inline-flex items-center gap-2"><span aria-hidden="true" className={`h-2 w-2 rounded-full ${m.dot}`} />{m.label}</span></Td>
                <Td numeric>{m.count ?? UNKNOWN}</Td>
              </tr>
            ))}
          </tbody>
        </Table>
      </Section>

      <Section title="Last 24 hours" description="From the usage ledger. Cost is shown with its basis, estimated or settled; unknown means the ledger holds no figure.">
        <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
          <Stat label="LLM spend" value={spend} />
          <Stat label="Tokens" value={tokens} />
          <Stat label="Requests" value={ledgerKnown ? formatCount(requests.toString()) : UNKNOWN} />
          <Stat label="Denied requests" value={deniedCount} />
        </div>
      </Section>

      <Section title="Recent policy denials" description="The latest denials of any age, newest first.">
        <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
          <Stat label="Policy denials (24 h)" value={formatCount(s.policy_denials_24h)} detail="From the registry, not the usage ledger" />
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
                  <Td muted>{d.timestamp ? new Date(d.timestamp).toLocaleString() : UNKNOWN}</Td>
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
        ? `The latest refresh of ${what} failed (${error.message}). The figures shown are from the last successful refresh at ${new Date(updatedAt).toLocaleTimeString()}.`
        : `Could not load ${what}: ${error.message}. Figures that depend on them are shown as unknown.`}
      {' '}<Button variant="link" onClick={onRetry}>Retry</Button>
    </Notice>
  )
}
