import { useState } from 'react'
import { useParams, useNavigate } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { getInstance, undeployInstance, getInstanceHistory } from '../api/client'
import {
  Page, PageHeader, Notice, Section, Panel, Button, ConfirmAction, Table, Th, Td, Time, EmptyState, Loading, LoadError, DescriptionList, Code, CodeBlock, StatusBadge, type Tone,
} from '../components/ui'
import { useToast } from '../components/Toast'
import { UNKNOWN } from '../api/usage'
import ShortId from '../components/ShortId'
import { useAccess } from '../hooks/useAccess'
import { moduleMeta } from '../moduleMeta'

const moduleOf = (plane: string | null | undefined) => (plane ? moduleMeta.find((m) => m.name === plane) : undefined)
const moduleLabel = (plane: string | null | undefined) => (plane ? moduleOf(plane)?.label ?? plane : UNKNOWN)

export default function InstanceDetail() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const toast = useToast()
  const [confirming, setConfirming] = useState(false)
  const developmentMode = useAccess().platform?.development_mode === true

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
  // Only a failed deploy explains a failed instance; a failed undeploy leaves the
  // status as it was and has its own row in the history.
  const newestFailure = [...(history.data ?? [])]
    .filter((e) => e.action === 'deploy' && e.success === false)
    .sort((a, b) => (Date.parse(b.timestamp) || 0) - (Date.parse(a.timestamp) || 0))[0]
  const failureText = history.isPending
    ? 'Deploy failed. The reason is not loaded yet; see the deploy history below.'
    : history.error
      ? 'Deploy failed. The reason is unknown because the deploy history did not load.'
      : !newestFailure
        ? 'Deploy failed. The deploy history has no failed deploy, so the reason is unknown.'
        : newestFailure.error
          ? `Deploy failed: ${newestFailure.error}`
          : 'Deploy failed. The server recorded no reason.'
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

      {inst.status === 'failed' && (
        <Notice tone="denied" role="alert">
          {failureText}
        </Notice>
      )}

      {developmentMode && (
        <Notice tone="warning" role="note">Development mode records this instance without applying anything to a cluster.</Notice>
      )}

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
        {(() => {
          const readinessBadge: { label: string; tone: Tone } = (() => {
            switch (inst.readiness?.state) {
              case 'ready':
                return { label: 'ready', tone: 'ok' }
              case 'not_ready':
                return { label: 'not ready', tone: 'denied' }
              case 'not_checked':
                return { label: 'not checked', tone: 'unknown' }
              default:
                return { label: inst.readiness?.state || UNKNOWN, tone: 'unknown' }
            }
          })()
          return (
            <DescriptionList items={[
              { term: 'Readiness', detail: <StatusBadge status={readinessBadge.label} tone={readinessBadge.tone} /> },
              { term: 'Readiness checked', detail: <Time value={inst.readiness?.checked_at} /> },
              { term: 'Readiness detail', detail: text(inst.readiness?.detail) },
              ...(inst.health ? [
                { term: 'Status', detail: inst.health.status ? <StatusBadge status={inst.health.status} /> : UNKNOWN },
                { term: 'Last check', detail: <Time value={inst.health.last_check} /> },
                { term: 'Latency', detail: inst.health.latency_ms === null || inst.health.latency_ms === undefined ? UNKNOWN : `${inst.health.latency_ms} ms` },
              ] : []),
            ]} />
          )
        })()}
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
                <Th>Reason</Th>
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
                  <Td mono wrap muted>{entry.error || (entry.success === true ? '' : entry.success === false ? 'none recorded' : UNKNOWN)}</Td>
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
