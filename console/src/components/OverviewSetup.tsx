import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { AccessPointListRow, SincePreset } from '../api/overview'
import { countNoun, listUsageRecords, presetSince } from '../api/usage'
import ConnectWizard from './ConnectWizard'
import { CoverageBadge } from './SubjectDetailPanel'
import { ErrorPanel } from './UsageError'
import { Button, Code, Field, Notice, Panel, Section, StatusBadge, TextLink, Time, selectClass } from './ui'

function RequestCheck({ id, since }: { id: string; since: SincePreset }) {
  // Check the ledger only on demand. A client may send real traffic outside this screen.
  const query = useQuery({
    queryKey: ['setup-latest-request', id, since],
    queryFn: () => listUsageRecords({ access_point_id: id, source: 'managed', since: presetSince(since) }, 1),
    retry: false,
    enabled: false,
    gcTime: 0,
  })
  const client = useQueryClient()
  const check = async () => {
    const result = await query.refetch()
    const latest = result.data?.records?.[0]
    if (result.isSuccess && latest?.access_point_id === id && latest.source === 'managed') {
      // The first call can arrive while Overview's summary is still fresh in cache.
      void client.invalidateQueries({ queryKey: ['overview-usage-summary', since] })
      void client.invalidateQueries({ queryKey: ['overview-subjects'] })
    }
  }
  const record = query.data?.records?.[0]
  const search = new URLSearchParams({ access_point_id: id, source: 'managed', since })

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-3">
        <Button onClick={check} disabled={query.isFetching}>
          {query.isFetching ? 'Checking…' : 'Check latest request'}
        </Button>
        <TextLink to={`/usage?${search}`}>View managed requests</TextLink>
      </div>
      <div aria-live="polite" className="break-words text-sm">
        {!query.isFetching && query.isFetchedAfterMount && (
          query.isError ? <ErrorPanel error={query.error} what="the latest request" onRetry={check} />
            : !record ? (
              <p className="text-muted">{query.data?.next_cursor
                ? 'No match on this page. Open managed requests to search older records.'
                : 'No matching record yet. Allow a few seconds for the ledger to update, then check again.'}</p>
            ) : record.access_point_id !== id || record.source !== 'managed' ? (
              <Notice tone="warning">The returned record does not match this access point and source.</Notice>
            ) : (
              <div className="space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <StatusBadge domain="usage" status={record.status || 'unknown'} />
                  {record.http_status && <Code>HTTP {record.http_status}</Code>}
                  <Code>{record.model_id || record.tool_name || record.operation || record.plane}</Code>
                  <Time value={record.started_at} />
                </div>
                {record.error_class && <p><Code>{record.error_class}</Code></p>}
                <p>Request ID <Code>{record.request_id || 'unknown'}</Code></p>
              </div>
            )
        )}
      </div>
    </div>
  )
}

function hasCoverage(row: AccessPointListRow) {
  return row.quota_coverage?.state === 'covered' || row.quota_coverage?.state === 'not_required'
}

export default function OverviewSetup({ rows, since, development }: {
  rows: AccessPointListRow[]
  since: SincePreset
  development: boolean
}) {
  const [choice, setChoice] = useState('')
  const [connecting, setConnecting] = useState<string | null>(null)
  const selected = rows.find(row => row.id === choice)
    ?? rows.find(row => development && row.id === 'local' && hasCoverage(row))
    ?? rows.find(hasCoverage)
    ?? rows[0]
  if (!selected) return null
  const { id, counts, quota_coverage: coverage } = selected
  const blocked = coverage?.state === 'uncovered'
  const local = development && id === 'local'
  return (
    <Section title="Client setup">
      <Panel>
        <div className="grid gap-5 sm:grid-cols-2 xl:grid-cols-3">
          <div className="min-w-0 space-y-3 sm:col-span-2 xl:col-span-1">
            <Field label="Access point" hint={counts && [
              countNoun(counts.models, 'model'),
              countNoun(counts.tools, 'tool connection'),
              countNoun(counts.skills, 'skill binding'),
            ].join(' · ')}>
              {control => (
                <select {...control} className={selectClass} value={id} onChange={e => setChoice(e.target.value)}>
                  {rows.map(row => (
                    <option key={row.id} value={row.id}>{row.display_name ? `${row.display_name} (${row.id})` : row.id}</option>
                  ))}
                </select>
              )}
            </Field>
            <div className="flex flex-wrap items-center gap-2">
              {coverage ? <CoverageBadge coverage={coverage} /> : <StatusBadge status="Quota coverage unknown" />}
              <TextLink to={`/access-points/${encodeURIComponent(id)}`}>Review settings</TextLink>
            </div>
          </div>
          <Section level={3} title="Configure your client" className="min-w-0">
            {hasCoverage(selected)
              ? <p className="text-muted">Choose a client to get its URLs, sign-in steps and configuration.</p>
              : <Notice tone="warning">{blocked
                ? 'Add a matching quota binding before sending a request.'
                : 'Check quota coverage before sending a request.'}</Notice>}
            <Button variant="primary" aria-haspopup="dialog" onClick={() => setConnecting(id)}>Choose client</Button>
          </Section>
          <Section level={3} title="Verify a request" className="min-w-0">
            <p className="text-muted">Compare the response header <Code>X-Aiplex-Request-Id</Code> with the latest managed record in the last {since}.</p>
            {local && hasCoverage(selected) && (
              <div className="flex flex-wrap items-center gap-2 text-muted">
                Local mock stack only
                <Code copyText="aiplex dev try" copyLabel="local test command">aiplex dev try</Code>
              </div>
            )}
            <RequestCheck id={id} since={since} />
          </Section>
        </div>
      </Panel>
      {connecting && <ConnectWizard accessPointId={connecting} onClose={() => setConnecting(null)} />}
    </Section>
  )
}
