import { useState } from 'react'
import { useParams, useNavigate } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { getInstance, undeployInstance, getInstanceHistory } from '../api/client'
import {
  Page, PageHeader, Section, Panel, Button, ConfirmAction, Table, Th, Td, Time, EmptyState, Loading, LoadError, DescriptionList, Code, CodeBlock, StatusBadge,
} from '../components/ui'
import { useToast } from '../components/Toast'
import { UNKNOWN } from '../api/usage'
import ShortId from '../components/ShortId'
import { moduleMeta } from '../moduleMeta'

const moduleOf = (plane: string | null | undefined) => (plane ? moduleMeta.find((m) => m.name === plane) : undefined)
const moduleLabel = (plane: string | null | undefined) => (plane ? moduleOf(plane)?.label ?? plane : UNKNOWN)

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
      navigate(moduleOf(instance.data?.plane)?.path ?? '/dashboard')
    },
  })

  if (instance.isLoading) return <Page><PageHeader title="Instance" back={{ to: '/dashboard', label: 'Dashboard', breadcrumbs: true }} /><Loading label="Loading instance" /></Page>

  if (instance.error) return <Page><PageHeader title="Instance" back={{ to: '/dashboard', label: 'Dashboard', breadcrumbs: true }} /><LoadError what="instance" error={instance.error} onRetry={() => void instance.refetch()} /></Page>

  const inst = instance.data!
  const text = (v: string | null | undefined) => v || UNKNOWN

  return (
    <Page>
      <PageHeader
        title={inst.display_name || inst.id}
        description={inst.display_name ? <>Instance <Code>{inst.id}</Code>.</> : 'Where this instance came from, how it is doing and what happened to it.'}
        meta={<StatusBadge status={inst.status} />}
        back={moduleOf(inst.plane) ? { to: moduleOf(inst.plane)!.path, label: moduleOf(inst.plane)!.label } : undefined}
        actions={<Button variant="danger" onClick={() => { undeploy.reset(); setConfirming(true) }} aria-expanded={confirming}>Undeploy</Button>}
      />

      {confirming && (
        <ConfirmAction
          message={`Undeploy ${inst.id}? This cannot be undone.`}
          confirmLabel="Confirm undeploy"
          pendingLabel="Undeploying…"
          pending={undeploy.isPending}
          error={undeploy.isError ? `Undeploy failed: ${undeploy.error.message}` : undefined}
          onConfirm={() => undeploy.mutate()}
          onCancel={() => { undeploy.reset(); setConfirming(false) }}
        />
      )}

      <Panel>
        <DescriptionList items={[
            { term: 'Module', detail: moduleLabel(inst.plane) },
            { term: 'Template', detail: text(inst.template_id) },
            { term: 'Namespace', detail: text(inst.namespace) },
            { term: 'Owner', detail: <ShortId value={inst.owner} empty={UNKNOWN} /> },
            { term: 'Deployed by', detail: <ShortId value={inst.deployed_by} empty={UNKNOWN} /> },
            { term: 'Deployed at', detail: <Time value={inst.deployed_at} /> },
            { term: 'Updated at', detail: <Time value={inst.updated_at} /> },
            { term: 'Replicas', detail: inst.replicas === null || inst.replicas === undefined ? UNKNOWN : String(inst.replicas) },
            ...(inst.spiffe_id ? [{ term: 'SPIFFE ID', detail: <Code>{inst.spiffe_id}</Code> }] : []),
        ]} />
      </Panel>

      <Section title="Health">
          {inst.health ? (
            <DescriptionList items={[
              { term: 'Status', detail: inst.health.status ? <StatusBadge status={inst.health.status} /> : UNKNOWN },
              { term: 'Last check', detail: <Time value={inst.health.last_check} /> },
              { term: 'Latency', detail: inst.health.latency_ms === null || inst.health.latency_ms === undefined ? UNKNOWN : `${inst.health.latency_ms} ms` },
            ]} />
          ) : (
            <EmptyState>No health data available.</EmptyState>
          )}
      </Section>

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
              {history.data.map((entry, i) => (
                <tr key={i}>
                  <Td muted><Time value={entry.timestamp} /></Td>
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
