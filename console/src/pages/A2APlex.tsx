import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { getCatalog, authenticatedRequest } from '../api/client'
import ShortId from '../components/ShortId'
import { Badge, Button, EmptyState, Field, LoadError, Loading, Page, PageHeader, Panel, Section, StatusBadge, Table, Td, Th, Tabs, inputClass } from '../components/ui'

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
}

interface AgentCardSummary {
  instance_id: string
  name: string
  url: string
  task_types: string[]
  status: string
}

const getAgentCards = () => authenticatedRequest<AgentCardSummary[]>('/api/v1/a2a/agents')
const getDelegations = () => authenticatedRequest<Delegation[]>('/api/v1/a2a/delegations')

type Tab = 'agents' | 'catalog' | 'delegations'

export default function A2APlex() {
  const navigate = useNavigate()
  const [tab, setTab] = useState<Tab>('agents')
  const [search, setSearch] = useState('')
  const catalog = useQuery({ queryKey: ['catalog', 'a2aplex'], queryFn: () => getCatalog('a2aplex') })
  const agentCards = useQuery({ queryKey: ['a2a-agents'], queryFn: getAgentCards })
  const delegations = useQuery({ queryKey: ['a2a-delegations'], queryFn: getDelegations })

  const activeQuery = tab === 'catalog' ? catalog : tab === 'delegations' ? delegations : agentCards

  const needle = search.toLowerCase()
  const filteredAgentCards = agentCards.data?.filter(card =>
    card.name?.toLowerCase().includes(needle) ||
    card.instance_id?.toLowerCase().includes(needle)
  ) || []

  return (
    <Page>
      <PageHeader
        module="a2aplex"
        title="A2APlex"
        description="Deploy agents that other agents can call, and review the delegations between them."
        actions={<Button variant="primary" onClick={() => navigate('/deploy?plane=a2aplex')}>Deploy A2A agent</Button>}
      />
      <Tabs
        label="A2APlex views"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'agents', label: 'Agents', count: agentCards.data?.length },
          { id: 'catalog', label: 'Catalog', count: catalog.data?.total },
          { id: 'delegations', label: 'Delegations' },
        ]}
      >
        {activeQuery.isLoading && <Loading label="Loading A2APlex data" />}
        {activeQuery.error && <LoadError what={tab === 'delegations' ? 'delegations' : tab === 'catalog' ? 'the catalog' : 'agents'} error={activeQuery.error} onRetry={() => void activeQuery.refetch()} />}

        {tab === 'agents' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Running A2A agents" description="Agents that are deployed and reachable through A2APlex.">
            <Field label="Search agents" className="max-w-sm">
              {(control) => <input {...control} type="search" placeholder="Name or ID" value={search} onChange={(e) => setSearch(e.target.value)} className={inputClass} />}
            </Field>
            {filteredAgentCards.length > 0 ? (
              <div className="grid gap-4 md:grid-cols-2">
                {filteredAgentCards.map((card) => (
                  <Panel key={card.instance_id} className="space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium text-fg">{card.name || card.instance_id}</span>
                      <StatusBadge status={card.status} />
                    </div>
                    <p className="break-all font-mono text-xs text-muted">{card.url}</p>
                    {card.task_types?.length > 0 && (
                      <div className="flex flex-wrap gap-1">
                        {card.task_types.map((scope) => <Badge key={scope}>{scope.replace('a2a:task:', '')}</Badge>)}
                      </div>
                    )}
                    <a href={`${card.url}/.well-known/agent.json`} className="block text-sm text-brand-600 hover:underline">View agent card</a>
                  </Panel>
                ))}
              </div>
            ) : agentCards.data?.length === 0 ? (
              <EmptyState action={<Button onClick={() => setTab('catalog')}>Browse catalog</Button>}>No A2A agents deployed yet.</EmptyState>
            ) : (
              <EmptyState>No agents match your search.</EmptyState>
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
                    <Button onClick={() => navigate(`/deploy?plane=a2aplex&template=${t.id}`)}>Deploy</Button>
                  </Panel>
                ))}
              </div>
            ) : (
              <EmptyState>The catalog has no A2A agent templates.</EmptyState>
            )}
          </Section>
        )}

        {tab === 'delegations' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Recent delegations" description="The 50 most recent delegations reported by agents. These are reports, not verified calls.">
            {delegations.data && delegations.data.length > 0 ? (
              <Table caption="Recent delegations">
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
                  </tr>
                </thead>
                <tbody>
                  {delegations.data.map((d) => (
                    <tr key={d.id}>
                      <Td mono>{d.caller_agent_id}</Td>
                      <Td mono>{d.callee_agent_id}</Td>
                      <Td><Badge>{d.task_type}</Badge></Td>
                      <Td><StatusBadge status={d.status} /></Td>
                      <Td numeric muted>{d.duration_ms != null ? `${d.duration_ms.toLocaleString('en-US')} ms` : 'unknown'}</Td>
                      <Td mono muted><ShortId value={d.trace_id} empty="unknown" /></Td>
                      <Td muted>{d.user_id || 'unknown'}</Td>
                      <Td muted>{d.reported_by || 'unknown'}</Td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            ) : (
              <EmptyState>No delegations recorded.</EmptyState>
            )}
          </Section>
        )}
      </Tabs>
    </Page>
  )
}
