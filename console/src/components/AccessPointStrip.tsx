import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { listAccessPoints } from '../api/accessPoints'
import { listAllOverviewAccessPoints } from '../api/overview'
import ConnectWizard from './ConnectWizard'
import { CoverageBadge } from './SubjectDetailPanel'
import { Button, Code, EmptyState, LinkButton, LoadError, Loading, Notice, Section, Table, Td, Th } from './ui'

/** Access points with their quota coverage. Uncovered ones reject requests and are flagged first. */
export default function AccessPointStrip() {
  const list = useQuery({ queryKey: ['access-points'], queryFn: listAccessPoints })
  const aps = list.data ?? []
  // One list call carries every access point's coverage; no per-access-point detail calls.
  const coverageList = useQuery({ queryKey: ['overview-access-point-list'], queryFn: listAllOverviewAccessPoints })
  const coverageById = new Map((coverageList.data ?? []).map(row => [row.id, row.quota_coverage]))
  const [connecting, setConnecting] = useState<string | null>(null)

  if (list.isLoading) return <Loading label="Loading access points…" />
  if (list.isError) return <LoadError what="access points" error={list.error} onRetry={() => void list.refetch()} />

  const uncovered = aps.filter(r => coverageById.get(r.id)?.state === 'uncovered')
  return (
    <Section title="Access points" actions={<LinkButton to="/access-points" variant="link">Manage access points</LinkButton>}>
      {uncovered.length > 0 && (
        <Notice tone="denied" role="alert">
          <strong>{uncovered.length === 1 ? '1 access point rejects' : `${uncovered.length} access points reject`} requests</strong> because no active quota binding covers {uncovered.length === 1 ? 'it' : 'them'}: {uncovered.map(r => r.id).join(', ')}.
        </Notice>
      )}
      {aps.length === 0 && (
        <EmptyState action={<LinkButton to="/access-points/new">Create access point</LinkButton>}>
          No access points yet. Create one to give a team its models and tools.
        </EmptyState>
      )}
      {aps.length > 0 && (
        <Table caption="Access points and quota coverage">
          <thead><tr><Th>Access point</Th><Th>Quota coverage</Th><Th><span className="sr-only">Actions</span></Th></tr></thead>
          <tbody>
            {aps.map(r => {
              const cov = coverageById.get(r.id)
              return (
                <tr key={r.id}>
                  <Td>
                    <div className="font-medium">{r.spec.display_name || r.id}</div>
                    {r.spec.display_name && <div><Code>{r.id}</Code></div>}
                  </Td>
                  <Td>
                    {coverageList.isLoading && <p role="status" className="text-xs text-muted">Checking quota coverage…</p>}
                    {coverageList.isError && <p className="text-xs text-status-warning-fg">Quota coverage unknown: {(coverageList.error as Error).message}</p>}
                    {coverageList.isSuccess && !cov && <p className="text-xs text-status-warning-fg">Quota coverage unknown: access point is not in the overview list.</p>}
                    {cov && <div aria-label={`Quota coverage for ${r.id}`}><CoverageBadge coverage={cov} /><p className="mt-1 text-xs text-muted">{cov.detail}</p></div>}
                  </Td>
                  <Td className="whitespace-nowrap">
                    <span className="inline-flex gap-3">
                      <LinkButton to={`/access-points/${encodeURIComponent(r.id)}`} variant="link" aria-label={`Open ${r.spec.display_name || r.id}`}>Open</LinkButton>
                      <Button variant="link" aria-label={`Connect a client to ${r.id}`} onClick={() => setConnecting(r.id)}>Connect</Button>
                    </span>
                  </Td>
                </tr>
              )
            })}
          </tbody>
        </Table>
      )}
      {connecting && <ConnectWizard accessPointId={connecting} onClose={() => setConnecting(null)} />}
    </Section>
  )
}
