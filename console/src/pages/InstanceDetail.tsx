import { useState } from 'react'
import { useParams, useNavigate } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { getInstance, undeployInstance, getInstanceHistory } from '../api/client'
import {
  Page, PageHeader, Section, Button, Table, Th, Td, EmptyState, Loading, LoadError, DescriptionList, Code, CodeBlock, StatusBadge,
} from '../components/ui'
import { useToast } from '../components/Toast'
import { UNKNOWN } from '../api/usage'
import ShortId from '../components/ShortId'

/** What GET /instances/{id}/history returns. The shared HistoryEntry type in api/client.ts is older; every field is optional here because the server may omit it. */
interface HistoryRow {
  timestamp?: string
  action?: string
  performed_by?: string
  success?: boolean
  duration_ms?: number
  template_id?: string
}

const MODULE_LABEL: Record<string, string> = {
  mcplex: 'MCPlex', a2aplex: 'A2APlex', llmplex: 'LLMPlex', skillsplex: 'SkillsPlex', clientplex: 'ClientPlex', quotaplex: 'QuotaPlex',
}
const moduleLabel = (plane: string | null | undefined) => (plane ? MODULE_LABEL[plane] ?? plane : UNKNOWN)

/** A timestamp the server did not send (or sent unparseable) is unknown, never the epoch or "Invalid Date". */
const when = (v: string | null | undefined): string => {
  if (!v) return UNKNOWN
  const d = new Date(v)
  return Number.isNaN(d.getTime()) ? UNKNOWN : d.toLocaleString()
}

export default function InstanceDetail() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const toast = useToast()
  const [confirming, setConfirming] = useState(false)

  const instance = useQuery({
    queryKey: ['instance', id],
    queryFn: () => getInstance(id!),
    enabled: !!id,
  })

  const history = useQuery({
    queryKey: ['instance-history', id],
    queryFn: () => getInstanceHistory(id!),
    enabled: !!id,
  })

  const undeploy = useMutation({
    mutationFn: () => undeployInstance(id!),
    onSuccess: () => {
      toast.success(`Instance ${id} undeployed.`)
      queryClient.invalidateQueries({ queryKey: ['instances'] })
      navigate(-1)
    },
    onError: (err: Error) => {
      toast.error(`Undeploy failed: ${err.message}`)
    },
  })

  if (instance.isLoading) return <Page><Loading label="Loading instance" /></Page>

  if (instance.error) return <Page><LoadError what="instance" error={instance.error} onRetry={() => void instance.refetch()} /></Page>

  const inst = instance.data!
  const text = (v: string | null | undefined) => v || UNKNOWN

  return (
    <Page>
      <PageHeader
        title={inst.display_name || inst.id}
        description={inst.display_name ? <>Instance <Code>{inst.id}</Code>.</> : 'Where this instance came from, how it is doing and what happened to it.'}
        meta={<StatusBadge status={inst.status} />}
        actions={confirming ? (
          <div role="group" aria-label="Confirm undeploy" className="flex flex-wrap items-center gap-2 text-sm">
            <span>Undeploy {inst.id}? This cannot be undone.</span>
            <Button
              variant="danger"
              onClick={() => undeploy.mutate(undefined, { onSettled: () => setConfirming(false) })}
              disabled={undeploy.isPending}
            >
              {undeploy.isPending ? 'Undeploying…' : 'Confirm undeploy'}
            </Button>
            <Button onClick={() => setConfirming(false)} disabled={undeploy.isPending}>Cancel</Button>
          </div>
        ) : (
          <Button variant="danger" onClick={() => setConfirming(true)}>Undeploy</Button>
        )}
      />

      <div className="grid gap-8 lg:grid-cols-2">
        <Section title="Instance info">
          <DescriptionList items={[
            { term: 'Module', detail: moduleLabel(inst.plane) },
            { term: 'Template', detail: text(inst.template_id) },
            { term: 'Namespace', detail: text(inst.namespace) },
            { term: 'Owner', detail: <ShortId value={inst.owner} empty={UNKNOWN} /> },
            { term: 'Deployed by', detail: <ShortId value={inst.deployed_by} empty={UNKNOWN} /> },
            { term: 'Deployed at', detail: when(inst.deployed_at) },
            { term: 'Updated at', detail: when(inst.updated_at) },
            { term: 'Replicas', detail: inst.replicas === null || inst.replicas === undefined ? UNKNOWN : String(inst.replicas) },
            ...(inst.spiffe_id ? [{ term: 'SPIFFE ID', detail: <Code>{inst.spiffe_id}</Code> }] : []),
          ]} />
        </Section>

        <Section title="Health">
          {inst.health ? (
            <DescriptionList items={[
              { term: 'Status', detail: inst.health.status ? <StatusBadge status={inst.health.status} /> : UNKNOWN },
              { term: 'Last check', detail: when(inst.health.last_check) },
              { term: 'Latency', detail: inst.health.latency_ms === null || inst.health.latency_ms === undefined ? UNKNOWN : `${inst.health.latency_ms}ms` },
            ]} />
          ) : (
            <EmptyState>No health data available.</EmptyState>
          )}
        </Section>
      </div>

      <Section title="Scopes">
        {inst.scopes === null || inst.scopes === undefined ? (
          <EmptyState>Scopes not reported.</EmptyState>
        ) : inst.scopes.length > 0 ? (
          <div className="flex flex-wrap gap-2">
            {inst.scopes.map((scope) => <Code key={scope}>{scope}</Code>)}
          </div>
        ) : (
          <EmptyState>No scopes registered.</EmptyState>
        )}
      </Section>

      {inst.config && Object.keys(inst.config).length > 0 && (
        <Section title="Configuration">
          <CodeBlock>{JSON.stringify(inst.config, null, 2)}</CodeBlock>
        </Section>
      )}

      <Section title="Deploy history">
        {history.isLoading ? (
          <Loading label="Loading history" />
        ) : history.error ? (
          <LoadError what="history" error={history.error} onRetry={() => void history.refetch()} />
        ) : history.data && history.data.length > 0 ? (
          <Table caption="Deploy history">
            <thead>
              <tr>
                <Th>Time</Th>
                <Th>Action</Th>
                <Th>Actor</Th>
                <Th>Outcome</Th>
                <Th align="right">Duration</Th>
              </tr>
            </thead>
            <tbody>
              {(history.data as HistoryRow[]).map((entry, i) => (
                <tr key={i}>
                  <Td muted>{when(entry.timestamp)}</Td>
                  <Td>{entry.action || UNKNOWN}</Td>
                  <Td muted><ShortId value={entry.performed_by} empty={UNKNOWN} /></Td>
                  <Td>
                    {entry.success === undefined
                      ? <StatusBadge status={UNKNOWN} tone="unknown" />
                      : <StatusBadge status={entry.success ? 'succeeded' : 'failed'} tone={entry.success ? 'ok' : 'denied'} />}
                  </Td>
                  <Td numeric muted>{entry.duration_ms === undefined || entry.duration_ms === null ? UNKNOWN : `${entry.duration_ms} ms`}</Td>
                </tr>
              ))}
            </tbody>
          </Table>
        ) : (
          <EmptyState>No history entries.</EmptyState>
        )}
      </Section>
    </Page>
  )
}
