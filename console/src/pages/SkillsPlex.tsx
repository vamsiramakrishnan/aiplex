import { useState } from 'react'
import { metaOf } from '../moduleMeta'
import { useQuery } from '@tanstack/react-query'
import { getCatalog, authenticatedRequest } from '../api/client'
import { trustTierTone } from '../api/marketplace'
import { listSharedSkills, type SharedSkill } from '../api/sharedAssets'
import { formatCount, UNKNOWN } from '../api/usage'
import { ErrorNotice } from '../components/Forbidden'
import SharedAssetTrustPanel from '../components/SharedAssetTrustPanel'
import ShortId from '../components/ShortId'
import { Badge, Button, Code, EmptyState, LinkButton, Loading, Notice, Page, PageHeader, Pager, Panel, ReloadButton, SearchField, Section, StatusBadge, Table, Td, TextLink, Th, Tabs, Time, checkboxClass } from '../components/ui'
import { useAccess } from '../hooks/useAccess'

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
  status?: string
  started_at: string
  duration_ms?: number
  trace_id?: string
  reported_by?: string
  reported_at?: string
}

interface InvocationsPage {
  invocations: SkillInvocation[]
  next_cursor?: string
}

function normalizeInvocationsPage(res: InvocationsPage | SkillInvocation[] | null | undefined): InvocationsPage {
  if (Array.isArray(res)) return { invocations: res }
  if (!res || typeof res !== 'object') return { invocations: [] }
  return { invocations: Array.isArray(res.invocations) ? res.invocations : [], next_cursor: res.next_cursor || undefined }
}

const getServers = () =>
  authenticatedRequest<SkillServer[]>('/api/v1/skills/servers')
const getInvocations = async (cursor = ''): Promise<InvocationsPage> => {
  const path = cursor
    ? `/api/v1/skills/invocations?cursor=${encodeURIComponent(cursor)}`
    : '/api/v1/skills/invocations'
  const res = await authenticatedRequest<InvocationsPage | SkillInvocation[]>(path)
  return normalizeInvocationsPage(res)
}

type Tab = 'servers' | 'catalog' | 'shared' | 'invocations'

export default function SkillsPlex() {
  const access = useAccess()
  const [tab, setTab] = useState<Tab>('servers')
  const [search, setSearch] = useState('')
  const [sharedSearch, setSharedSearch] = useState('')
  const [includeUnadmitted, setIncludeUnadmitted] = useState(false)
  const [selectedShared, setSelectedShared] = useState<SharedSkill | null>(null)
  const [invocationCursor, setInvocationCursor] = useState('')
  const [invocationCursors, setInvocationCursors] = useState<string[]>([])

  const catalog = useQuery({ queryKey: ['catalog', 'skillsplex'], queryFn: () => getCatalog('skillsplex') })
  const servers = useQuery({ queryKey: ['skill-servers'], queryFn: getServers })
  const invocations = useQuery({ queryKey: ['skill-invocations', invocationCursor], queryFn: () => getInvocations(invocationCursor) })
  const sharedSkills = useQuery({
    queryKey: ['shared-skills', sharedSearch, includeUnadmitted],
    queryFn: () => listSharedSkills({ q: sharedSearch, include_unadmitted: access.isOperator && includeUnadmitted }),
    enabled: tab === 'shared',
  })

  const activeQuery = tab === 'catalog' ? catalog : tab === 'invocations' ? invocations : tab === 'shared' ? sharedSkills : servers

  const needle = search.toLowerCase()
  const filteredServers =
    servers.data?.filter(
      (s) => s.name?.toLowerCase().includes(needle) || s.instance_id?.toLowerCase().includes(needle),
    ) || []

  const invocationRows = invocations.data?.invocations ?? []
  const nextInvocationCursor = invocations.data?.next_cursor

  function nextInvocations(cursor: string) {
    setInvocationCursors((prev) => [...prev, invocationCursor])
    setInvocationCursor(cursor)
  }

  function prevInvocations() {
    setInvocationCursors((prev) => {
      const copy = [...prev]
      const prevCursor = copy.pop() ?? ''
      setInvocationCursor(prevCursor)
      return copy
    })
  }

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
          { id: 'shared', label: 'Shared skills' },
          { id: 'invocations', label: 'Invocations' },
        ]}
      >
        {activeQuery.isLoading && <Loading label="Loading SkillsPlex data" />}
        {activeQuery.error && <ErrorNotice error={activeQuery.error} what={tab === 'invocations' ? 'invocations' : tab === 'catalog' ? 'the catalog' : tab === 'shared' ? 'shared skills' : 'skill servers'} onRetry={() => void activeQuery.refetch()} />}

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

        {tab === 'shared' && !activeQuery.isLoading && !activeQuery.error && (
          <Section
            title="Shared skills"
            description="Versioned, content-addressed skill bundles shared within this tenant, with earned trust metrics and operator quarantine controls."
            actions={<ReloadButton onClick={() => void sharedSkills.refetch()} fetching={sharedSkills.isFetching} label="Reload shared skills" />}
          >
            <div className="mb-4 flex flex-wrap items-end justify-between gap-3">
              <SearchField label="Search shared skills" placeholder="Name or ID" value={sharedSearch} onChange={setSharedSearch} />
              {access.isOperator && (
                <label className="flex items-center gap-2 text-sm text-fg">
                  <input
                    type="checkbox"
                    className={checkboxClass}
                    checked={includeUnadmitted}
                    onChange={(e) => setIncludeUnadmitted(e.target.checked)}
                  />
                  Include quarantined or unadmitted skills
                </label>
              )}
            </div>
            {(sharedSkills.data?.length ?? 0) === 0 ? (
              <EmptyState>No shared skills visible in this view.</EmptyState>
            ) : (
              <Table caption="Shared skills">
                <thead>
                  <tr>
                    <Th>Skill</Th>
                    <Th>Latest version</Th>
                    <Th>Visibility</Th>
                    <Th>Trust</Th>
                    <Th align="right">Trust score</Th>
                    <Th align="right">Wilson lower bound</Th>
                    <Th><span className="sr-only">Inspect</span></Th>
                  </tr>
                </thead>
                <tbody>
                  {sharedSkills.data!.map((sk) => (
                    <tr key={sk.id}>
                      <Td>
                        <div className="font-medium text-fg">{sk.name || sk.id}</div>
                        <Code nowrap>{sk.id}</Code>
                        {sk.description && <div className="mt-1 text-xs text-muted">{sk.description}</div>}
                      </Td>
                      <Td mono>{sk.latest_version || UNKNOWN}</Td>
                      <Td><Badge>{sk.visibility || UNKNOWN}</Badge></Td>
                      <Td><StatusBadge status={sk.trust?.tier || UNKNOWN} tone={trustTierTone(sk.trust?.tier)} /></Td>
                      <Td numeric>{typeof sk.trust?.trust_score === 'number' ? sk.trust.trust_score.toFixed(3) : UNKNOWN}</Td>
                      <Td numeric>{typeof sk.trust?.wilson_lower_bound === 'number' ? sk.trust.wilson_lower_bound.toFixed(3) : UNKNOWN}</Td>
                      <Td>
                        <Button size="sm" aria-label={`Inspect trust for ${sk.id}`} onClick={() => setSelectedShared(sk)}>
                          Trust & quarantine
                        </Button>
                      </Td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            )}
            {selectedShared && (
              <div className="mt-6">
                <SharedAssetTrustPanel
                  plane="skill"
                  assetId={selectedShared.id}
                  assetName={selectedShared.name}
                  version={selectedShared.latest_version}
                  digest={selectedShared.latest_digest}
                  revision={selectedShared.revision}
                  onClose={() => setSelectedShared(null)}
                />
              </div>
            )}
          </Section>
        )}

        {tab === 'invocations' && !activeQuery.isLoading && !activeQuery.error && (
          <Section title="Recent invocations" description="Skill invocations reported by agents. Status and durations are self-reported, not verified calls.">
            <Notice tone="unknown" className="mb-3">
              Reported history — recorded from skill invocation reports (`reported_by`), not independently verified execution. Missing outcomes are shown as unknown.
            </Notice>
            {invocationRows.length > 0 ? (
              <Table caption="Reported skill invocations">
                <thead>
                  <tr>
                    <Th>Agent</Th>
                    <Th>Skill</Th>
                    <Th>Server</Th>
                    <Th>Status</Th>
                    <Th align="right">Duration</Th>
                    <Th>Trace</Th>
                    <Th>User</Th>
                    <Th>Reported by</Th>
                    <Th>Reported at</Th>
                  </tr>
                </thead>
                <tbody>
                  {invocationRows.map((inv) => (
                    <tr key={inv.id}>
                      <Td mono>{inv.agent_id}</Td>
                      <Td><Badge>{inv.skill_name}</Badge></Td>
                      <Td mono>{inv.instance_id}</Td>
                      <Td><StatusBadge domain="skill-invocation" status={inv.status || 'unknown'} /></Td>
                      <Td numeric muted>{inv.duration_ms != null ? `${formatCount(inv.duration_ms)} ms` : 'unknown'}</Td>
                      <Td mono muted><ShortId value={inv.trace_id} empty="unknown" /></Td>
                      <Td muted>{inv.user_id ?? 'unknown'}</Td>
                      <Td mono muted><ShortId value={inv.reported_by} empty="unknown" /></Td>
                      <Td muted>{inv.reported_at ? <Time value={inv.reported_at} /> : 'unknown'}</Td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            ) : (
              <EmptyState>
                {nextInvocationCursor
                  ? 'No invocations appeared on this page; choose Older to keep paging.'
                  : invocationCursors.length > 0
                    ? 'No older skill invocations recorded.'
                    : 'No skill invocations recorded.'}
              </EmptyState>
            )}
            {(invocationCursors.length > 0 || !!nextInvocationCursor) && (
              <Pager
                page={invocationCursors.length + 1}
                hasPrevious={invocationCursors.length > 0}
                hasNext={!!nextInvocationCursor}
                previousLabel="Newer"
                nextLabel="Older"
                onPrevious={prevInvocations}
                onNext={() => nextInvocationCursor && nextInvocations(nextInvocationCursor)}
                disabled={invocations.isFetching}
                summary={invocationRows.length > 0 ? `${invocationRows.length} ${invocationRows.length === 1 ? 'invocation' : 'invocations'} on this page` : undefined}
              />
            )}
          </Section>
        )}
      </Tabs>
    </Page>
  )
}
