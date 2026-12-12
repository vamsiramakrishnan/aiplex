import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useAccess } from '../hooks/useAccess'
import { legacyAgentSelectors, listAccessPoints } from '../api/accessPoints'
import { listAllOverviewAccessPoints, type QuotaCoverage } from '../api/overview'
import ConnectWizard from './ConnectWizard'
import { CoverageBadge } from './SubjectDetailPanel'
import { Button, Code, EmptyState, LinkButton, LoadError, Loading, Notice, Section, Table, TextLink, Td, Th } from './ui'

/** The coverage badge, with its sentence under it only when the reader has to act: not covered, unavailable or unknown. For covered and not required the sentence is the badge's title. */
export function CoverageCell({ coverage }: { coverage: QuotaCoverage }) {
  const quiet = coverage.state === 'covered' || coverage.state === 'not_required'
  if (quiet) return <span title={coverage.detail}><CoverageBadge coverage={coverage} /></span>
  return <><CoverageBadge coverage={coverage} /><p className="mt-1 text-xs text-muted">{coverage.detail}</p></>
}

/** Access points with their quota coverage. The Overview flags uncovered access points above the table. */
export default function AccessPointStrip() {
  const access = useAccess()
  const list = useQuery({ queryKey: ['access-points'], queryFn: listAccessPoints })
  const aps = list.data ?? []
  // One list call carries every access point's coverage; no per-access-point detail calls.
  const coverageList = useQuery({ queryKey: ['overview-access-point-list'], queryFn: listAllOverviewAccessPoints })
  const coverageById = new Map((coverageList.data ?? []).map(row => [row.id, row.quota_coverage]))
  const [connecting, setConnecting] = useState<string | null>(null)

  if (list.isLoading) return <Loading label="Loading access points…" />
  if (list.isError) return <LoadError what="access points" error={list.error} onRetry={() => void list.refetch()} />

  const legacyAgentAps = aps.filter(r => legacyAgentSelectors(r.spec).length > 0)
  return (
    <Section title="Access points" actions={<LinkButton to="/access-points" variant="link">Manage access points</LinkButton>}>
      {legacyAgentAps.length > 0 && (
        <Notice tone="warning" role="note">
          <strong>Legacy agent selectors on {legacyAgentAps.map(r => r.id).join(', ')}</strong> never matches at runtime; replace them with canonical <Code>principal-...</Code> IDs in Access points.
        </Notice>
      )}
      {aps.length === 0 && (
        <EmptyState action={access.isAdmin
          ? <LinkButton variant="primary" to="/access-points/new">Create access point</LinkButton>
          : <Button variant="primary" disabledReason={access.reason('admin')}>Create access point</Button>}>
          {access.isAdmin
            ? 'Create an access point to give a team one URL for its models and tools.'
            : 'Ask an administrator to create an access point for your team.'}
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
                    <div className="font-medium"><TextLink to={`/access-points/${encodeURIComponent(r.id)}`}>{r.spec.display_name || r.id}</TextLink></div>
                    {r.spec.display_name && <div><Code>{r.id}</Code></div>}
                  </Td>
                  <Td>
                    {coverageList.isLoading && <p role="status" className="text-xs text-muted">Checking quota coverage…</p>}
                    {coverageList.isError && <Notice tone="warning" role="note">Quota coverage unknown: {(coverageList.error as Error).message}</Notice>}
                    {coverageList.isSuccess && !cov && <Notice tone="warning" role="note">Quota coverage unknown: access point is not in the overview list.</Notice>}
                    {cov && <div aria-label={`Quota coverage for ${r.id}`}><CoverageCell coverage={cov} /></div>}
                  </Td>
                  <Td className="whitespace-nowrap">
                    <Button variant="link" aria-label={`Connect a client to ${r.id}`} onClick={() => setConnecting(r.id)}>Connect</Button>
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
