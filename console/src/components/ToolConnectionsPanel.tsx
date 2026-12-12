import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { describeAuth, describePolicy, getToolAuthCatalog, getToolConnection, listToolConnections, type ToolConnectionRecord } from '../api/toolAuth'
import { errorStatus, knownRevision, rulesOf } from '../api/toolConnections'
import ToolAuthEditor from './ToolAuthEditor'
import ToolConnectionCreate from './ToolConnectionCreate'
import ToolConnectionDelete from './ToolConnectionDelete'
import ToolConnectionTools from './ToolConnectionTools'
import { describeSchemaPin } from '../api/toolAuth'
import ToolRulesPanel from './ToolRulesPanel'
import ToolSchemaPinPanel from './ToolSchemaPinPanel'
import ToolAuthorizationPanel from './ToolAuthorizationPanel'
import { Button, Code, EmptyState, LoadError, Loading, Notice, Section, Table, Td, Th, ReloadButton } from './ui'

type View = { kind: 'create' } | { kind: 'auth' | 'tools' | 'rules' | 'schema_pin' | 'oauth' | 'delete'; id: string }

export default function ToolConnectionsPanel() {
  const queryClient = useQueryClient()
  const [view, setView] = useState<View | null>(null)
  const connections = useQuery({ queryKey: ['tool-connections'], queryFn: listToolConnections })
  const catalog = useQuery({ queryKey: ['tool-auth-types'], queryFn: getToolAuthCatalog })

  const rows = connections.data
  // A failed refresh keeps the rows already on screen; they may be out of date, so nothing is editable until a reload succeeds.
  const stale = connections.isError && !!rows
  const record = view && view.kind !== 'create' ? rows?.find((r) => r.id === view.id) : undefined

  const replace = (updated: ToolConnectionRecord) => {
    queryClient.setQueryData<ToolConnectionRecord[]>(['tool-connections'], (prev) => (prev ?? []).map((r) => (r.id === updated.id ? updated : r)))
  }
  const reload = async (id: string) => {
    replace(await getToolConnection(id))
  }
  const refreshList = () => queryClient.invalidateQueries({ queryKey: ['tool-connections'] })

  if (connections.isLoading || catalog.isLoading) return <Loading label="Loading tool connections" />
  if (connections.isError && !rows) return <LoadError what="tool connections" error={connections.error} onRetry={() => void connections.refetch()} />

  const staleWhy = 'Reload first: the list may be out of date.'
  // While the list is stale the alert above says so in words; a row whose revision is unknown has no such sentence, so it carries its reason.
  const rowWhy = (r: ToolConnectionRecord) => (!stale && !knownRevision(r.revision) ? 'The revision is unknown. Reload first.' : undefined)
  const rowOff = (r: ToolConnectionRecord) => stale || !knownRevision(r.revision)
  const addWhy = !stale && !catalog.data ? 'The auth types did not load.' : !stale && view?.kind === 'create' ? 'The form is already open.' : undefined

  return (
    <Section
      title="Connected MCP servers"
      description="Connections to MCP servers, each with its auth type, tool policy and rules."
      actions={(
        <>
          <Button variant="primary" disabledReason={addWhy} disabled={stale} title={stale ? staleWhy : undefined} onClick={() => setView({ kind: 'create' })}>Add connection</Button>
          <ReloadButton onClick={() => void connections.refetch()} fetching={connections.isFetching} />
        </>
      )}
    >
      {catalog.error && (
        <Notice tone="denied" role="alert">
          Could not load auth types, so connections cannot be created or their auth edited: {catalog.error.message}{' '}
          <Button variant="link" onClick={() => void catalog.refetch()}>Retry</Button>
        </Notice>
      )}
      {stale && (
        <Notice tone="denied" role="alert">
          Could not refresh tool connections: {connections.error?.message}. The rows below were read earlier and may be out of date.{' '}
          <Button variant="link" onClick={() => void connections.refetch()}>Retry</Button>
        </Notice>
      )}
      {view?.kind === 'create' && catalog.data && (
        <ToolConnectionCreate catalog={catalog.data} onCancel={() => setView(null)}
          onCreated={(created) => {
            queryClient.setQueryData<ToolConnectionRecord[]>(['tool-connections'], (prev) => [...(prev ?? []).filter((r) => r.id !== created.id), created])
            setView(created.spec.execution?.mode === 'isolated-session' ? { kind: 'tools', id: created.id } : null)
            void refreshList()
          }} />
      )}

      {rows?.length === 0 ? (
        <EmptyState>No tool connections yet. Add one to let access points offer the tools of an MCP server.</EmptyState>
      ) : (
        <Table caption={stale ? 'Tool connections (possibly out of date)' : 'Tool connections with their auth type and tool policy'}>
          <thead>
            <tr>
              <Th>Connection</Th>
              <Th>Auth</Th>
              <Th>Tool policy</Th>
              <Th>Schema pin</Th>
              <Th align="right">Rules</Th>
              <Th><span className="sr-only">Actions</span></Th>
            </tr>
          </thead>
          <tbody>
            {rows?.map((r) => (
              <tr key={r.id}>
                <Td><Code nowrap>{r.id}</Code></Td>
                <Td>{describeAuth(r.spec, catalog.data)}</Td>
                <Td muted>{describePolicy(r.spec.tools)}</Td>
                <Td muted>{describeSchemaPin(r.spec.schema_pin)}</Td>
                <Td numeric muted>{rulesOf(r.spec).length}</Td>
                <Td className="whitespace-nowrap">
                  <div className="flex gap-2">
                    <Button size="sm" disabledReason={!catalog.data ? 'The auth types did not load.' : rowWhy(r)} disabled={rowOff(r)} title={stale ? staleWhy : undefined} onClick={() => setView({ kind: 'auth', id: r.id })} aria-label={`Edit auth for ${r.id}`}>Edit auth</Button>
                    <Button size="sm" onClick={() => setView({ kind: 'tools', id: r.id })} aria-label={`List tools of ${r.id}`}>Tools</Button>
                    <Button size="sm" onClick={() => setView({ kind: 'rules', id: r.id })} aria-label={`Rules of ${r.id}`}>Rules</Button>
                    <Button size="sm" disabledReason={rowWhy(r)} disabled={rowOff(r)} title={stale ? staleWhy : undefined} onClick={() => setView({ kind: 'schema_pin', id: r.id })} aria-label={`Schema pin for ${r.id}`}>Schema pin</Button>
                    <Button size="sm" onClick={() => setView({ kind: 'oauth', id: r.id })} aria-label={`OAuth authorization for ${r.id}`}>OAuth</Button>
                    <Button size="sm" variant="danger" disabledReason={rowWhy(r)} disabled={rowOff(r)} title={stale ? staleWhy : undefined} onClick={() => setView({ kind: 'delete', id: r.id })} aria-label={`Delete ${r.id}`}>Delete</Button>
                  </div>
                </Td>
              </tr>
            ))}
          </tbody>
        </Table>
      )}

      {record && view?.kind === 'auth' && catalog.data && (
        <ToolAuthEditor key={`${record.id}@${record.revision}`} record={record} catalog={catalog.data}
          onSaved={(saved) => { replace(saved); setView(null) }}
          onReload={() => reload(record.id)}
          onCancel={() => setView(null)} />
      )}
      {record && view?.kind === 'tools' && <ToolConnectionTools key={record.id} id={record.id} isolated={record.spec.execution?.mode === 'isolated-session'} onClose={() => setView(null)} />}
      {record && view?.kind === 'rules' && (
        <ToolRulesPanel key={record.id} record={record} stale={stale}
          onSaved={replace} onReload={() => reload(record.id)} onClose={() => setView(null)} />
      )}
      {record && view?.kind === 'schema_pin' && (
        <ToolSchemaPinPanel key={`${record.id}@${record.revision}`} record={record}
          disabled={rowOff(record)} disabledReason={stale ? staleWhy : rowWhy(record)}
          onUpdated={() => void refreshList()} onClose={() => setView(null)} />
      )}
      {record && view?.kind === 'oauth' && (
        <ToolAuthorizationPanel key={record.id} connectionId={record.id} onClose={() => setView(null)} />
      )}
      {record && view?.kind === 'delete' && (
        <ToolConnectionDelete key={`${record.id}@${record.revision}`} record={record}
          onDeleted={() => {
            queryClient.setQueryData<ToolConnectionRecord[]>(['tool-connections'], (prev) => (prev ?? []).filter((r) => r.id !== record.id))
            setView(null)
            void refreshList()
          }}
          onReload={async () => {
            try { await reload(record.id) } catch (e) {
              if (errorStatus(e) !== 404) throw e
              // Deleted by someone else: the list is stale, not the connection.
              setView(null)
              await refreshList()
            }
          }}
          onCancel={() => setView(null)} />
      )}
      {view && view.kind !== 'create' && !record && <Notice tone="denied" role="alert">{view.id} is no longer in the list. Reload the list.</Notice>}
    </Section>
  )
}
