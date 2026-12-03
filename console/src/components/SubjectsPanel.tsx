import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { listSubjects, type OverviewSubject, type SubjectKind } from '../api/overview'
import { errorStatus } from '../api/accessPoints'
import SubjectTable, { type SubjectRow } from './SubjectTable'
import { CostText, RequestsText, TokensText, lastSeenShort, lastSeenText } from './OverviewUsageCells'
import { Button, LoadError, Loading, Notice } from './ui'

const KIND_NOUN: Record<SubjectKind, string> = { agent: 'agents', user: 'users', client: 'clients' }

/** One tab of the home view: the subjects of a kind, with usage, paged. */
export default function SubjectsPanel({ kind, since, onOpen }: { kind: SubjectKind; since: string; onOpen: (s: OverviewSubject) => void }) {
  const [cursors, setCursors] = useState<string[]>([''])
  useEffect(() => setCursors(['']), [kind, since])
  const cursor = cursors[cursors.length - 1]
  const q = useQuery({ queryKey: ['overview-subjects', kind, since, cursor], queryFn: () => listSubjects(kind, since, cursor) })

  if (q.isLoading) return <Loading label={`Loading ${KIND_NOUN[kind]}…`} />
  if (q.isError) {
    if (errorStatus(q.error) === 403) return <Notice tone="denied" role="alert">The overview is available to administrators and deployers only.</Notice>
    return <LoadError what={KIND_NOUN[kind]} error={q.error} onRetry={() => void q.refetch()} />
  }
  const page = q.data!
  const byId = new Map(page.subjects.map(s => [s.id, s]))
  const rows: SubjectRow[] = page.subjects.map(s => ({
    kind: s.kind, id: s.id, label: s.display_name,
    // The long explanation of the source is in the Details panel; here it is the tooltip.
    detail: <span title={s.identity.detail || undefined}>{s.identity.source}</span>,
  }))
  // The server's limitations and the derivation of users, said once.
  const limitations = [
    ...(page.limitations ?? []),
    ...(page.derived_from && page.derived_from.length > 0 && kind === 'user' ? [`Users are derived from: ${page.derived_from.join(', ')}.`] : []),
  ]
  return (
    <div className="space-y-3">
      {limitations.length > 0 && <p className="text-xs text-muted">{limitations.join(' ')}</p>}
      {page.usage_truncated && (
        <Notice tone="warning" role="alert">Usage is truncated: totals cover only the newest ledger records scanned. Choose a shorter range for complete numbers.</Notice>
      )}
      {!page.usage_available && <Notice tone="warning" role="note">The usage ledger is not configured, so usage and last seen are unavailable (shown as unknown).</Notice>}
      <SubjectTable
        rows={rows}
        caption={`${KIND_NOUN[kind]} overview`}
        empty={`No ${KIND_NOUN[kind]} found for this range; choose a longer range to look further back.`}
        detailHeader="Identity"
        hideKind
        columns={[
          { header: 'Access points', cell: r => { const aps = byId.get(r.id)?.access_points ?? []; return aps.length ? aps.join(', ') : '—' } },
          { header: 'Last seen', cell: r => (page.usage_available ? <span className="whitespace-nowrap" title={lastSeenText(byId.get(r.id)?.last_seen)}>{lastSeenShort(byId.get(r.id)?.last_seen)}</span> : 'unknown') },
          { header: 'Requests', numeric: true, cell: r => <RequestsText usage={page.usage_available ? byId.get(r.id)?.usage : null} /> },
          { header: 'Tokens', numeric: true, cell: r => <TokensText usage={page.usage_available ? byId.get(r.id)?.usage : null} /> },
          { header: 'Cost', numeric: true, cell: r => <CostText usage={page.usage_available ? byId.get(r.id)?.usage : null} /> },
        ]}
        actions={r => <Button variant="link" aria-label={`Details for ${r.id}`} data-details-for={r.id} onClick={() => onOpen(byId.get(r.id)!)}>Details</Button>}
      />
      {rows.length > 0 && (
        <div className="flex items-center gap-3">
          <Button size="sm" disabled={cursors.length <= 1} onClick={() => setCursors(c => c.slice(0, -1))}>Previous</Button>
          <span className="text-xs text-muted">Page {cursors.length}</span>
          <Button size="sm" disabled={!page.next_cursor} onClick={() => setCursors(c => [...c, page.next_cursor!])}>Next</Button>
        </div>
      )}
    </div>
  )
}
