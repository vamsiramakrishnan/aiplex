import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { listAccessPoints } from '../api/accessPoints'
import { listAllOverviewAccessPoints } from '../api/overview'
import AccessPointSummaryCard from './AccessPointSummaryCard'
import ConnectWizard from './ConnectWizard'
import { CoverageBadge } from './SubjectDetailPanel'
import { Button, EmptyState, LinkButton, LoadError, Loading, Notice, Section } from './ui'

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
      <ul className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
        {aps.map(r => {
          const cov = coverageById.get(r.id)
          return (
            <li key={r.id}>
              <AccessPointSummaryCard spec={r.spec} revision={r.revision} footer={
                <div className="space-y-2">
                  {coverageList.isLoading && <p role="status" className="text-xs text-muted">Checking quota coverage…</p>}
                  {coverageList.isError && <p className="text-xs text-status-warning-fg">Quota coverage unknown: {(coverageList.error as Error).message}</p>}
                  {coverageList.isSuccess && !cov && <p className="text-xs text-status-warning-fg">Quota coverage unknown: access point is not in the overview list.</p>}
                  {cov && <div aria-label={`Quota coverage for ${r.id}`}><CoverageBadge coverage={cov} /><p className="mt-1 text-xs text-muted">{cov.detail}</p></div>}
                  <div className="flex gap-3">
                    <LinkButton to={`/access-points/${encodeURIComponent(r.id)}`} variant="link" aria-label={`Open ${r.spec.display_name || r.id}`}>Open</LinkButton>
                    <Button variant="link" aria-label={`Connect a client to ${r.id}`} onClick={() => setConnecting(r.id)}>Connect</Button>
                  </div>
                </div>
              } />
            </li>
          )
        })}
      </ul>
      {connecting && <ConnectWizard accessPointId={connecting} onClose={() => setConnecting(null)} />}
    </Section>
  )
}
