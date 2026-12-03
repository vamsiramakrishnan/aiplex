import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate } from 'react-router-dom'
import { getCatalog, listInstances } from '../api/client'
import { countOf } from '../api/counts'
import ToolConnectionsPanel from '../components/ToolConnectionsPanel'
import { Badge, Button, EmptyState, Field, LoadError, Loading, Page, PageHeader, Panel, Section, StatusBadge, Table, Tabs, Td, Th, inputClass } from '../components/ui'

type Tab = 'instances' | 'catalog' | 'connections'

export default function MCPlex() {
  const navigate = useNavigate()
  const [tab, setTab] = useState<Tab>('instances')
  const [search, setSearch] = useState('')
  const catalog = useQuery({ queryKey: ['catalog', 'mcplex'], queryFn: () => getCatalog('mcplex') })
  const instances = useQuery({ queryKey: ['instances', 'mcplex'], queryFn: () => listInstances('mcplex') })

  const activeQuery = tab === 'catalog' ? catalog : instances

  const needle = search.toLowerCase()
  const filteredInstances = instances.data?.filter(i =>
    i.display_name?.toLowerCase().includes(needle) ||
    i.id?.toLowerCase().includes(needle) ||
    i.template_id?.toLowerCase().includes(needle)
  ) || []

  return (
    <Page>
      <PageHeader module="mcplex" title="MCPlex" description="MCP servers that agents call as tools: deployed instances, the catalog they come from, and the tool connections to servers you host elsewhere." />

      <Tabs
        label="MCPlex views"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'instances', label: 'Instances', count: instances.isSuccess ? (instances.data ?? []).length : undefined },
          { id: 'catalog', label: 'Catalog', count: catalog.data?.total },
          { id: 'connections', label: 'Tool connections' },
        ]}
      >
        {tab === 'connections' && <ToolConnectionsPanel />}
        {tab !== 'connections' && activeQuery.isLoading && <Loading label={tab === 'catalog' ? 'Loading catalog' : 'Loading instances'} />}
        {tab !== 'connections' && activeQuery.error && <LoadError what={tab === 'catalog' ? 'the catalog' : 'instances'} error={activeQuery.error} onRetry={() => void activeQuery.refetch()} />}

        {tab === 'instances' && !instances.isLoading && !instances.error && (
          <Section title="Deployed MCP servers" description="MCP servers deployed from the catalog.">
            {!instances.data?.length ? (
              <EmptyState action={<Button onClick={() => setTab('catalog')}>Browse the catalog</Button>}>
                No MCP server instances yet. Instances are MCP servers deployed from the catalog to a cluster.
              </EmptyState>
            ) : (
              <>
                <Field label="Search instances" className="max-w-sm">
                  {(control) => <input {...control} type="search" placeholder="Name or template" value={search} onChange={(e) => setSearch(e.target.value)} className={inputClass} />}
                </Field>
                {filteredInstances.length === 0 ? (
                  <EmptyState>No instance matches &ldquo;{search}&rdquo;.</EmptyState>
                ) : (
                  <Table caption="MCP server instances">
                    <thead>
                      <tr><Th>Name</Th><Th>Template</Th><Th>Status</Th><Th>Scopes</Th></tr>
                    </thead>
                    <tbody>
                      {filteredInstances.map((inst) => (
                        <tr key={inst.id}>
                          <Td><Link to={`/instances/${encodeURIComponent(inst.id)}`} className="font-medium text-brand-600 hover:underline">{inst.display_name || inst.id}</Link></Td>
                          <Td muted>{inst.template_id}</Td>
                          <Td><StatusBadge status={inst.status} /></Td>
                          <Td muted>{countOf(inst.scopes, 'tool')}</Td>
                        </tr>
                      ))}
                    </tbody>
                  </Table>
                )}
              </>
            )}
          </Section>
        )}

        {tab === 'catalog' && !catalog.isLoading && !catalog.error && (
          <Section title="MCP server templates" description="Templates you can deploy as MCP servers.">
            {!catalog.data?.templates?.length ? (
              <EmptyState>The catalog has no MCP server templates.</EmptyState>
            ) : (
              <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                {catalog.data.templates.map((t) => (
                  <Panel key={t.id} className="space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium text-fg">{t.name}</span>
                      {t.verified && <Badge>Verified</Badge>}
                    </div>
                    <p className="text-sm text-muted">{t.description}</p>
                    <Button onClick={() => navigate(`/deploy?plane=mcplex&template=${t.id}`)} aria-label={`Deploy ${t.name}`}>Deploy</Button>
                  </Panel>
                ))}
              </div>
            )}
          </Section>
        )}
      </Tabs>
    </Page>
  )
}
