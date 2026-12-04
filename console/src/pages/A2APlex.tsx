import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { getCatalog, authenticatedRequest } from '../api/client'
import { tabLabel } from '../api/counts'
import StatusBadge from '../components/StatusBadge'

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

export default function A2APlex() {
  const navigate = useNavigate()
  const [tab, setTab] = useState<'agents' | 'catalog' | 'delegations'>('agents')
  const [search, setSearch] = useState('')
  const catalog = useQuery({ queryKey: ['catalog', 'a2aplex'], queryFn: () => getCatalog('a2aplex') })
  const agentCards = useQuery({ queryKey: ['a2a-agents'], queryFn: getAgentCards })
  const delegations = useQuery({ queryKey: ['a2a-delegations'], queryFn: getDelegations })

  const activeQuery = tab === 'catalog' ? catalog : tab === 'delegations' ? delegations : agentCards

  const filteredAgentCards = agentCards.data?.filter(card =>
    card.name?.toLowerCase().includes(search.toLowerCase()) ||
    card.instance_id?.toLowerCase().includes(search.toLowerCase())
  ) || []

  return (
    <div>
      <div className="flex items-center justify-between mb-2">
        <h1 className="text-2xl font-bold">A2APlex</h1>
        <button
          onClick={() => navigate('/deploy?plane=a2aplex')}
          className="px-3 py-1.5 bg-brand-600 text-brand-contrast text-sm rounded hover:bg-brand-700"
        >
          Deploy A2A Agent
        </button>
      </div>
      <p className="text-gray-600 dark:text-gray-400 mb-6">Deployed agent instances, deployment templates, and reported delegation history.</p>

      <div className="flex flex-wrap gap-2 mb-6">
        {(['agents', 'catalog', 'delegations'] as const).map((t) => (
          <button
            key={t}
            onClick={() => setTab(t)}
            className={`px-4 py-2 rounded text-sm capitalize ${tab === t ? 'bg-brand-600 text-brand-contrast' : 'bg-gray-100 dark:bg-gray-800'}`}
          >
            {t === 'agents' ? tabLabel('Deployed agents', agentCards.data?.length) :
             t === 'catalog' ? tabLabel('Deployment templates', catalog.data?.total) :
             tabLabel('Delegations', delegations.data?.length)}
          </button>
        ))}
      </div>

      {activeQuery.isLoading && <p role="status">Loading module data…</p>}
      {activeQuery.error && <p role="alert" className="text-status-denied-fg mb-4">Could not load module data: {activeQuery.error.message}</p>}

      {tab === 'agents' && !activeQuery.isLoading && !activeQuery.error && (
        <div>
          <h3 className="font-semibold text-lg mb-3">Running A2A Agents</h3>
          <div className="mb-4">
            <input
              type="text"
              aria-label="Search agents" placeholder="Search agents..."
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="w-full border rounded px-3 py-2 text-sm"
            />
          </div>
          {filteredAgentCards.length > 0 ? (
            <div className="grid grid-cols-2 gap-4">
              {filteredAgentCards.map((card) => (
                <div key={card.instance_id} className="bg-white rounded-lg shadow p-4 dark:bg-gray-900">
                  <div className="flex items-center justify-between mb-2">
                    <h4 className="font-semibold">{card.name || card.instance_id}</h4>
                    <StatusBadge domain="instance" status={card.status} />
                  </div>
                  <p className="text-xs text-gray-600 dark:text-gray-400 mb-2 font-mono">{card.url}</p>
                  <div className="flex gap-1 flex-wrap">
                    {card.task_types?.map((scope) => {
                      const label = scope.replace('a2a:task:', '')
                      return (
                        <span key={scope} className="px-1.5 py-0.5 bg-brand-50 text-brand-700 text-xs rounded">
                          {label}
                        </span>
                      )
                    })}
                  </div>
                  <a
                    href={`${card.url}/.well-known/agent.json`}
                    className="text-xs text-brand-600 hover:underline mt-2 block"
                  >
                    View Agent Card
                  </a>
                </div>
              ))}
            </div>
          ) : (
            <div className="text-gray-600 dark:text-gray-400 text-sm">
              {agentCards.data?.length === 0 ? (
                <div className="bg-white rounded-lg shadow p-6 text-center dark:bg-gray-900">
                  <p className="mb-3">No A2A agents deployed yet.</p>
                  <button
                    onClick={() => setTab('catalog')}
                    className="px-3 py-1.5 bg-brand-600 text-brand-contrast text-sm rounded hover:bg-brand-700"
                  >
                    Browse deployment templates
                  </button>
                </div>
              ) : (
                <p>No agents match your search.</p>
              )}
            </div>
          )}
        </div>
      )}

      {tab === 'catalog' && !activeQuery.isLoading && !activeQuery.error && (
        <div className="grid grid-cols-2 gap-4">
          {catalog.data?.templates?.map((t) => (
            <div key={t.id} className="bg-white rounded-lg shadow p-4 dark:bg-gray-900">
              <div className="flex items-center justify-between mb-2">
                <h3 className="font-semibold">{t.name}</h3>
                {t.verified && <span className="text-xs text-status-ok-fg">Verified</span>}
              </div>
              <p className="text-sm text-gray-600 dark:text-gray-400 mb-3">{t.description}</p>
              <button
                onClick={() => navigate(`/deploy?plane=a2aplex&template=${t.id}`)}
                className="px-3 py-1.5 bg-brand-600 text-brand-contrast text-sm rounded hover:bg-brand-700"
              >
                Deploy
              </button>
            </div>
          ))}
        </div>
      )}

      {tab === 'delegations' && !activeQuery.isLoading && !activeQuery.error && (
        <div>
          <h3 className="font-semibold text-lg mb-3">Recent Delegations</h3>
          {delegations.data && delegations.data.length > 0 ? (
            <div className="bg-white rounded-lg shadow dark:bg-gray-900">
              <table className="w-full text-sm">
                <thead className="bg-gray-50 dark:bg-gray-900">
                  <tr>
                    <th className="text-left px-4 py-3">Caller</th>
                    <th className="text-left px-4 py-3">Callee</th>
                    <th className="text-left px-4 py-3">Task</th>
                    <th className="text-left px-4 py-3">Status</th>
                    <th className="text-left px-4 py-3">Duration</th>
                    <th className="text-left px-4 py-3">Trace</th>
                    <th className="text-left px-4 py-3">User</th>
                  </tr>
                </thead>
                <tbody>
                  {delegations.data.map((d) => (
                    <tr key={d.id} className="border-t">
                      <td className="px-4 py-3 font-mono text-xs">{d.caller_agent_id}</td>
                      <td className="px-4 py-3 font-mono text-xs">{d.callee_agent_id}</td>
                      <td className="px-4 py-3">
                        <span className="px-1.5 py-0.5 bg-brand-50 text-brand-700 text-xs rounded">
                          {d.task_type}
                        </span>
                      </td>
                      <td className="px-4 py-3"><StatusBadge domain="delegation" status={d.status} /></td>
                      <td className="px-4 py-3 text-gray-600 dark:text-gray-400">
                        {d.duration_ms != null ? `${d.duration_ms}ms` : 'unknown'}
                      </td>
                      <td className="px-4 py-3 text-gray-600 dark:text-gray-400 font-mono text-xs">
                        {d.trace_id ? d.trace_id.slice(0, 8) : 'unknown'}
                      </td>
                      <td className="px-4 py-3 text-gray-600 dark:text-gray-400 text-xs">{d.user_id}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p className="text-gray-600 dark:text-gray-400 text-sm">No delegations recorded.</p>
          )}
        </div>
      )}
    </div>
  )
}
