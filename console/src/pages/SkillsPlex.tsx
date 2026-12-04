import { useState } from 'react'
import { metaOf } from '../moduleMeta'
import { useQuery } from '@tanstack/react-query'
import { getCatalog, authenticatedRequest } from '../api/client'
import { formatCount } from '../api/usage'
import ShortId from '../components/ShortId'
import { Badge, Button, Code, EmptyState, LinkButton, LoadError, Loading, Page, PageHeader, Panel, SearchField, Section, StatusBadge, Table, Td, TextLink, Th, Tabs } from '../components/ui'

interface SkillServer {
  instance_id: string
  name: string
  url: string
  skill_bundle?: string
  skills: string[]
  status: string
}

interface SkillInvocation {
  id: string
  agent_id: string
  instance_id: string
  skill_name: string
  user_id?: string
  status: string
  started_at: string
  duration_ms?: number
  trace_id?: string
}

const getServers = () =>
  authenticatedRequest<SkillServer[]>('/api/v1/skills/servers')
const getInvocations = () =>
  authenticatedRequest<SkillInvocation[]>('/api/v1/skills/invocations')

type Tab = 'servers' | 'catalog' | 'invocations'

export default function SkillsPlex() {
  const [tab, setTab] = useState<Tab>('servers')
  const [search, setSearch] = useState('')

  const catalog = useQuery({ queryKey: ['catalog', 'skillsplex'], queryFn: () => getCatalog('skillsplex') })
  const servers = useQuery({ queryKey: ['skill-servers'], queryFn: getServers })
  const invocations = useQuery({ queryKey: ['skill-invocations'], queryFn: getInvocations })

  const activeQuery = tab === 'catalog' ? catalog : tab === 'invocations' ? invocations : servers

  const needle = search.toLowerCase()
  const filteredServers =
    servers.data?.filter(
      (s) => s.name?.toLowerCase().includes(needle) || s.instance_id?.toLowerCase().includes(needle),
    ) || []

  return (
    <Page>
      <PageHeader
        module="skillsplex"
        title="SkillsPlex"
        description={metaOf('skillsplex').description}
        actions={<LinkButton variant="primary" to="/deploy?plane=skillsplex">Deploy skill server</LinkButton>}
      />
      <Tabs
        label="SkillsPlex views"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'servers', label: 'Deployed servers', count: servers.data?.length },
          { id: 'catalog', label: 'Deployment templates', count: catalog.data?.total },
          { id: 'invocations', label: 'Invocations' },
        ]}
      >
        {activeQuery.isLoading && <Loading label="Loading SkillsPlex data" />}
        {activeQuery.error && <LoadError what={tab === 'invocations' ? 'invocations' : tab === 'catalog' ? 'the catalog' : 'skill servers'} error={activeQuery.error} onRetry={() => void activeQuery.refetch()} />}

        {tab === 'servers' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Running skill servers" description="Skill servers that are deployed and reachable through SkillsPlex.">
            {!!servers.data?.length && <SearchField label="Search skill servers" placeholder="Name or ID" value={search} onChange={setSearch} />}
            {filteredServers.length > 0 ? (
              <div className="grid gap-4 md:grid-cols-2">
                {filteredServers.map((s) => (
                  <Panel key={s.instance_id} className="space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium text-fg">{s.name || s.instance_id}</span>
                      <StatusBadge domain="instance" status={s.status} />
                    </div>
                    <p className="break-all font-mono text-xs text-muted">{s.url}</p>
                    {s.skill_bundle && <p className="text-xs text-muted">Bundle: <Code>{s.skill_bundle}</Code></p>}
                    {s.skills?.length > 0 && (
                      <div className="flex flex-wrap gap-1">
                        {s.skills.map((scope) => <Badge key={scope}>{scope.replace('skill:invoke:', '')}</Badge>)}
                      </div>
                    )}
                    <TextLink href={`${s.url}/.well-known/skills.json`} className="block text-sm">View skills manifest</TextLink>
                  </Panel>
                ))}
              </div>
            ) : servers.data?.length === 0 ? (
              <EmptyState action={<Button onClick={() => setTab('catalog')}>Browse deployment templates</Button>}>No skill servers deployed yet.</EmptyState>
            ) : (
              <EmptyState>No skill servers match &ldquo;{search}&rdquo;.</EmptyState>
            )}
          </Section>
        )}

        {tab === 'catalog' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Skill server templates" description="Templates you can deploy as skill servers.">
            {catalog.data?.templates?.length ? (
              <div className="grid gap-4 md:grid-cols-2">
                {catalog.data.templates.map((t: { id: string; name: string; description?: string; verified?: boolean }) => (
                  <Panel key={t.id} className="space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium text-fg">{t.name}</span>
                      {t.verified && <Badge>Verified</Badge>}
                    </div>
                    <p className="text-sm text-muted">{t.description}</p>
                    <LinkButton to={`/deploy?plane=skillsplex&template=${t.id}`} aria-label={`Deploy ${t.name}`}>Deploy</LinkButton>
                  </Panel>
                ))}
              </div>
            ) : (
              <EmptyState>The catalog has no skill server templates.</EmptyState>
            )}
          </Section>
        )}

        {tab === 'invocations' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Recent invocations" description="The 100 most recent skill invocations reported by agents. These are reports, not verified calls.">
            {invocations.data && invocations.data.length > 0 ? (
              <Table caption="Recent skill invocations">
                <thead>
                  <tr>
                    <Th>Agent</Th>
                    <Th>Skill</Th>
                    <Th>Server</Th>
                    <Th>Status</Th>
                    <Th align="right">Duration</Th>
                    <Th>Trace</Th>
                    <Th>User</Th>
                  </tr>
                </thead>
                <tbody>
                  {invocations.data.map((inv) => (
                    <tr key={inv.id}>
                      <Td mono>{inv.agent_id}</Td>
                      <Td><Badge>{inv.skill_name}</Badge></Td>
                      <Td mono>{inv.instance_id}</Td>
                      <Td><StatusBadge domain="skill-invocation" status={inv.status} /></Td>
                      <Td numeric muted>{inv.duration_ms != null ? `${formatCount(inv.duration_ms)} ms` : 'unknown'}</Td>
                      <Td mono muted><ShortId value={inv.trace_id} empty="unknown" /></Td>
                      <Td muted>{inv.user_id ?? 'unknown'}</Td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            ) : (
              <EmptyState>No skill invocations recorded.</EmptyState>
            )}
          </Section>
        )}
      </Tabs>
    </Page>
  )
}
