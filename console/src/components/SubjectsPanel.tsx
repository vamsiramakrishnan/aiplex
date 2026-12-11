import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { listSubjects, type OverviewSubject, type SubjectKind } from '../api/overview'
import { errorStatus } from '../api/accessPoints'
import SubjectTable, { type SubjectRow } from './SubjectTable'
import { CostText, LastSeen, RequestsText, TokensText } from './OverviewUsageCells'
import { UsageTruncationNotice } from './UsageTruncationNotice'
import { LoadError, Loading, Notice, Pager } from './ui'

/** The server's derived_from values for users, in plain words. An unknown value is shown as received. */
const DERIVED_FROM_WORDS: Record<string, string> = {
  'access-point subjects.principals': 'access point principals',
  'usage ledger (caller_kind=user) within the window': 'usage records of user callers in this range',
}
export const derivedFromText = (values: readonly string[]): string => values.map((v) => DERIVED_FROM_WORDS[v] ?? v).join(', ')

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
  // Group the directory explanation, keeping every other server warning in view.
  const userSources = kind === 'user' && !!page.derived_from?.length
  const directory = (note: string) => userSources && (
    note.startsWith('There is no user directory.') || note.startsWith('Users who have not appeared in the ledger window')
  )
  const limitations = (page.limitations ?? []).filter(note => !directory(note))
  return (
    <div className="space-y-3">
      {userSources && <details className="text-xs text-muted">
        <summary className="cursor-pointer">Which users appear here?</summary>
        <p className="mt-2">This list uses {derivedFromText(page.derived_from ?? [])}.</p>
        <p className="mt-1">{(page.limitations ?? []).filter(directory).join(' ')}</p>
      </details>}
      {limitations.length > 0 && <p className="text-xs text-muted">{limitations.join(' ')}</p>}
      <UsageTruncationNotice truncated={page.usage_truncated} subject="Usage" />
      {!page.usage_available && <Notice tone="warning" role="note">The usage ledger is not configured, so usage and last seen are unavailable (shown as unknown).</Notice>}
      <SubjectTable
        rows={rows}
        caption={`${KIND_NOUN[kind]} overview`}
        empty={page.next_cursor ? `No ${KIND_NOUN[kind]} on this page; choose Next to see more.` : `No ${KIND_NOUN[kind]} found for this range; choose a longer range to look further back.`}
        detailHeader="Identity"
        hideKind
        columns={[
          // Access point IDs never split at a hyphen; the list breaks only between IDs.
          { header: 'Access points', cell: r => { const aps = byId.get(r.id)?.access_points ?? []; return aps.length ? <span className="font-mono text-xs">{aps.map((a, i) => <span key={a}>{i > 0 && ', '}<span className="whitespace-nowrap">{a}</span></span>)}</span> : '—' } },
          { header: 'Last seen', cell: r => (page.usage_available ? <span className="whitespace-nowrap"><LastSeen value={byId.get(r.id)?.last_seen} state={byId.get(r.id)?.last_seen_state} /></span> : 'unknown') },
          { header: 'Requests', numeric: true, cell: r => <RequestsText usage={page.usage_available ? byId.get(r.id)?.usage : null} /> },
          { header: 'Tokens', numeric: true, cell: r => <TokensText usage={page.usage_available ? byId.get(r.id)?.usage : null} /> },
          { header: 'Cost', numeric: true, cell: r => <CostText usage={page.usage_available ? byId.get(r.id)?.usage : null} /> },
        ]}
        onOpen={r => onOpen(byId.get(r.id)!)}
      />
      <Pager page={cursors.length} hasPrevious={cursors.length > 1} hasNext={!!page.next_cursor}
        disabled={q.isFetching} onPrevious={() => setCursors(c => c.slice(0, -1))} onNext={() => setCursors(c => [...c, page.next_cursor!])} />
    </div>
  )
}
