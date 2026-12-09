import { useState } from 'react'
import { metaOf } from '../moduleMeta'
import { useQuery } from '@tanstack/react-query'
import { getCatalog, authenticatedRequest } from '../api/client'
import { trustTierTone } from '../api/marketplace'
import { listSharedAgents, type SharedAgent } from '../api/sharedAssets'
import { formatCount, UNKNOWN } from '../api/usage'
import { ErrorNotice } from '../components/Forbidden'
import SharedAssetTrustPanel from '../components/SharedAssetTrustPanel'
import ShortId from '../components/ShortId'
import { Badge, Button, Code, CodeBlock, EmptyState, LinkButton, LoadError, Loading, Notice, Page, PageHeader, Pager, Panel, ReloadButton, SearchField, Section, StatusBadge, Table, Td, Th, Tabs, Time, checkboxClass } from '../components/ui'
import { useAccess } from '../hooks/useAccess'

interface Delegation {
  id: string
  caller_agent_id: string
  callee_agent_id: string
  task_type: string
  status: string
  user_id: string
  started_at: string
  completed_at?: string
  duration_ms?: number
  trace_id?: string
  span_id?: string
  parent_span_id?: string
  reported_by?: string
  updated_by?: string
  updated_at?: string
}

interface DelegationsPage {
  delegations: Delegation[]
  next_cursor?: string
}

interface AgentCardSummary {
  instance_id: string
  name: string
  url: string
  task_types: string[]
  status: string
}

function normalizeDelegationsPage(res: DelegationsPage | Delegation[] | null | undefined): DelegationsPage {
  if (Array.isArray(res)) return { delegations: res }
  if (!res || typeof res !== 'object') return { delegations: [] }
  return { delegations: Array.isArray(res.delegations) ? res.delegations : [], next_cursor: res.next_cursor || undefined }
}

const getAgentCards = () => authenticatedRequest<AgentCardSummary[]>('/api/v1/a2a/agents')
const getDelegations = async (cursor = ''): Promise<DelegationsPage> => {
  const params = new URLSearchParams({ limit: '50', cursor })
  const res = await authenticatedRequest<DelegationsPage | Delegation[]>(`/api/v1/a2a/delegations?${params.toString()}`)
  return normalizeDelegationsPage(res)
}

/** The card is served at the agent's endpoint and needs the caller's identity, so it is fetched with the session token, not opened as a link. */
function AgentCard({ card }: { card: AgentCardSummary }) {
  const [open, setOpen] = useState(false)
  const cardPath = `${card.url}/.well-known/agent.json`
  const query = useQuery({ queryKey: ['a2a-agent-card', cardPath], queryFn: () => authenticatedRequest<unknown>(cardPath), enabled: open, retry: false })
  const panelId = `agent-card-${card.instance_id}`
  return (
    <div className="space-y-2">
      <Button size="sm" aria-expanded={open} aria-controls={panelId} aria-label={`${open ? 'Hide' : 'View'} agent card of ${card.name || card.instance_id}`} onClick={() => setOpen(!open)}>{open ? 'Hide agent card' : 'View agent card'}</Button>
      <div id={panelId}>
        {open && (query.isPending ? <Loading label="Loading agent card" />
          : query.isError ? <LoadError what="the agent card" error={query.error} onRetry={() => void query.refetch()} />
          : <CodeBlock label={`Agent card of ${card.name || card.instance_id}`} maxHeight="sm" copyText={JSON.stringify(query.data, null, 2)} copyLabel="agent card">{JSON.stringify(query.data, null, 2)}</CodeBlock>)}
      </div>
    </div>
  )
}

type Tab = 'agents' | 'catalog' | 'shared' | 'delegations'

export default function A2APlex() {
  const access = useAccess()
  const [tab, setTab] = useState<Tab>('agents')
  const [search, setSearch] = useState('')
  const [sharedSearch, setSharedSearch] = useState('')
  const [includeUnadmitted, setIncludeUnadmitted] = useState(false)
  const [selectedShared, setSelectedShared] = useState<SharedAgent | null>(null)
  const [delegationCursor, setDelegationCursor] = useState('')
  const [delegationCursors, setDelegationCursors] = useState<string[]>([])
  const catalog = useQuery({ queryKey: ['catalog', 'a2aplex'], queryFn: () => getCatalog('a2aplex') })
  const agentCards = useQuery({ queryKey: ['a2a-agents'], queryFn: getAgentCards })
  const delegations = useQuery({ queryKey: ['a2a-delegations', delegationCursor], queryFn: () => getDelegations(delegationCursor) })
  const sharedAgents = useQuery({
    queryKey: ['shared-agents', sharedSearch, includeUnadmitted],
    queryFn: () => listSharedAgents({ q: sharedSearch, include_unadmitted: access.isOperator && includeUnadmitted }),
    enabled: tab === 'shared',
  })

  const activeQuery = tab === 'catalog' ? catalog : tab === 'delegations' ? delegations : tab === 'shared' ? sharedAgents : agentCards

  const needle = search.toLowerCase()
  const filteredAgentCards = agentCards.data?.filter(card =>
    card.name?.toLowerCase().includes(needle) ||
    card.instance_id?.toLowerCase().includes(needle)
  ) || []

  const delegationRows = delegations.data?.delegations ?? []
  const nextDelegationCursor = delegations.data?.next_cursor

  function nextDelegations(cursor: string) {
    setDelegationCursors((prev) => [...prev, delegationCursor])
    setDelegationCursor(cursor)
  }

  function prevDelegations() {
    setDelegationCursors((prev) => {
      const copy = [...prev]
      const prevCursor = copy.pop() ?? ''
      setDelegationCursor(prevCursor)
      return copy
    })
  }

  return (
    <Page>
      <PageHeader
        module="a2aplex"
        title="A2APlex"
        description={metaOf('a2aplex').description}
        actions={<LinkButton variant="primary" to="/deploy?plane=a2aplex">Deploy A2A agent</LinkButton>}
      />
      <Tabs
        label="A2APlex views"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'agents', label: 'Deployed agents', count: agentCards.data?.length },
          { id: 'catalog', label: 'Deployment templates', count: catalog.data?.total },
          { id: 'shared', label: 'Shared agents' },
          { id: 'delegations', label: 'Delegations' },
        ]}
      >
        {activeQuery.isLoading && <Loading label="Loading A2APlex data" />}
        {activeQuery.error && <ErrorNotice error={activeQuery.error} what={tab === 'delegations' ? 'delegations' : tab === 'catalog' ? 'the catalog' : tab === 'shared' ? 'shared agents' : 'agents'} onRetry={() => void activeQuery.refetch()} />}

        {tab === 'agents' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Running A2A agents" description="Agents that are deployed and reachable through A2APlex.">
            {!!agentCards.data?.length && <SearchField label="Search agents" placeholder="Name or ID" value={search} onChange={setSearch} />}
            {filteredAgentCards.length > 0 ? (
              <div className="grid gap-4 md:grid-cols-2">
                {filteredAgentCards.map((card) => (
                  <Panel key={card.instance_id} className="space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium text-fg">{card.name || card.instance_id}</span>
                      <StatusBadge domain="instance" status={card.status} />
                    </div>
                    <p className="text-xs text-muted">Endpoint <Code>{card.url}</Code></p>
                    {card.task_types?.length > 0 && (
                      <div className="flex flex-wrap gap-1">
                        {card.task_types.map((scope) => <Badge key={scope}>{scope.replace('a2a:task:', '')}</Badge>)}
                      </div>
                    )}
                    <AgentCard card={card} />
                  </Panel>
                ))}
              </div>
            ) : agentCards.data?.length === 0 ? (
              <EmptyState action={<Button onClick={() => setTab('catalog')}>Browse deployment templates</Button>}>No A2A agents deployed yet.</EmptyState>
            ) : (
              <EmptyState>No agents match &ldquo;{search}&rdquo;.</EmptyState>
            )}
          </Section>
        )}

        {tab === 'catalog' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Agent templates" description="Templates you can deploy as A2A agents.">
            {catalog.data?.templates?.length ? (
              <div className="grid gap-4 md:grid-cols-2">
                {catalog.data.templates.map((t) => (
                  <Panel key={t.id} className="space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium text-fg">{t.name}</span>
                      {t.verified && <Badge>Verified</Badge>}
                    </div>
                    <p className="text-sm text-muted">{t.description}</p>
                    <LinkButton to={`/deploy?plane=a2aplex&template=${t.id}`} aria-label={`Deploy ${t.name}`}>Deploy</LinkButton>
                  </Panel>
                ))}
              </div>
            ) : (
              <EmptyState>The catalog has no A2A agent templates.</EmptyState>
            )}
          </Section>
        )}

        {tab === 'shared' && !activeQuery.isLoading && !activeQuery.error && (
          <Section
            title="Shared agents"
            description="Versioned shared A2A agent definitions with earned trust scores and operator quarantine controls."
            actions={<ReloadButton onClick={() => void sharedAgents.refetch()} fetching={sharedAgents.isFetching} label="Reload shared agents" />}
          >
            <div className="mb-4 flex flex-wrap items-end justify-between gap-3">
              <SearchField label="Search shared agents" placeholder="Name or ID" value={sharedSearch} onChange={setSharedSearch} />
              {access.isOperator && (
                <label className="flex items-center gap-2 text-sm text-fg">
                  <input
                    type="checkbox"
                    className={checkboxClass}
                    checked={includeUnadmitted}
                    onChange={(e) => setIncludeUnadmitted(e.target.checked)}
                  />
                  Include quarantined or unadmitted agents
                </label>
              )}
            </div>
            {(sharedAgents.data?.length ?? 0) === 0 ? (
              <EmptyState>No shared agents visible in this view.</EmptyState>
            ) : (
              <Table caption="Shared agents">
                <thead>
                  <tr>
                    <Th>Agent</Th>
                    <Th>Latest version</Th>
                    <Th>Visibility</Th>
                    <Th>Trust</Th>
                    <Th align="right">Trust score</Th>
                    <Th align="right">Wilson lower bound</Th>
                    <Th><span className="sr-only">Inspect</span></Th>
                  </tr>
                </thead>
                <tbody>
                  {sharedAgents.data!.map((ag) => {
                    const label = ag.name || ag.spec?.name || ag.id
                    return (
                      <tr key={ag.id}>
                        <Td>
                          <div className="font-medium text-fg">{label}</div>
                          <Code nowrap>{ag.id}</Code>
                          {(ag.description || ag.spec?.description) && (
                            <div className="mt-1 text-xs text-muted">{ag.description || ag.spec?.description}</div>
                          )}
                        </Td>
                        <Td mono>{ag.latest_version || UNKNOWN}</Td>
                        <Td><Badge>{ag.visibility || UNKNOWN}</Badge></Td>
                        <Td><StatusBadge status={ag.trust?.tier || UNKNOWN} tone={trustTierTone(ag.trust?.tier)} /></Td>
                        <Td numeric>{typeof ag.trust?.trust_score === 'number' ? ag.trust.trust_score.toFixed(3) : UNKNOWN}</Td>
                        <Td numeric>{typeof ag.trust?.wilson_lower_bound === 'number' ? ag.trust.wilson_lower_bound.toFixed(3) : UNKNOWN}</Td>
                        <Td>
                          <Button size="sm" aria-label={`Inspect trust for ${ag.id}`} onClick={() => setSelectedShared(ag)}>
                            Trust & quarantine
                          </Button>
                        </Td>
                      </tr>
                    )
                  })}
                </tbody>
              </Table>
            )}
            {selectedShared && (
              <div className="mt-6">
                <SharedAssetTrustPanel
                  plane="agent"
                  assetId={selectedShared.id}
                  assetName={selectedShared.name || selectedShared.spec?.name}
                  version={selectedShared.latest_version}
                  digest={selectedShared.latest_digest}
                  revision={selectedShared.revision}
                  onClose={() => setSelectedShared(null)}
                />
              </div>
            )}
          </Section>
        )}

        {tab === 'delegations' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Delegations" description="Delegations reported by agents. Status and durations are self-reported, not verified calls or settled runtime enforcement.">
            <Notice tone="unknown" className="mb-3">
              Reported history — recorded from agent delegation reports (`reported_by`), not independently verified gateway calls.
            </Notice>
            {delegationRows.length > 0 ? (
              <Table caption="Reported delegations">
                <thead>
                  <tr>
                    <Th>Caller</Th>
                    <Th>Callee</Th>
                    <Th>Task</Th>
                    <Th>Status</Th>
                    <Th align="right">Duration</Th>
                    <Th>Trace</Th>
                    <Th>User</Th>
                    <Th>Reported by</Th>
                    <Th>Updated by</Th>
                  </tr>
                </thead>
                <tbody>
                  {delegationRows.map((d) => (
                    <tr key={d.id}>
                      <Td mono>{d.caller_agent_id}</Td>
                      <Td mono>{d.callee_agent_id}</Td>
                      <Td><Badge>{d.task_type}</Badge></Td>
                      <Td><StatusBadge domain="delegation" status={d.status || 'unknown'} /></Td>
                      <Td numeric muted>{d.duration_ms != null ? `${formatCount(d.duration_ms)} ms` : 'unknown'}</Td>
                      <Td mono muted><ShortId value={d.trace_id} empty="unknown" /></Td>
                      <Td muted>{d.user_id || 'unknown'}</Td>
                      <Td mono muted><ShortId value={d.reported_by} empty="unknown" /></Td>
                      <Td muted>
                        {d.updated_by ? (
                          <span>
                            <ShortId value={d.updated_by} />
                            {d.updated_at && <span className="ml-1.5 text-xs">(<Time value={d.updated_at} />)</span>}
                          </span>
                        ) : 'not updated'}
                      </Td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            ) : (
              <EmptyState>
                {nextDelegationCursor
                  ? 'No delegations appeared on this page; choose Older to keep paging.'
                  : delegationCursors.length > 0
                    ? 'No older delegations recorded.'
                    : 'No delegations recorded.'}
              </EmptyState>
            )}
            {(delegationCursors.length > 0 || !!nextDelegationCursor) && (
              <Pager
                page={delegationCursors.length + 1}
                hasPrevious={delegationCursors.length > 0}
                hasNext={!!nextDelegationCursor}
                previousLabel="Newer"
                nextLabel="Older"
                onPrevious={prevDelegations}
                onNext={() => nextDelegationCursor && nextDelegations(nextDelegationCursor)}
                disabled={delegations.isFetching}
                summary={delegationRows.length > 0 ? `${delegationRows.length} ${delegationRows.length === 1 ? 'delegation' : 'delegations'} on this page` : undefined}
              />
            )}
          </Section>
        )}
      </Tabs>
    </Page>
  )
}
