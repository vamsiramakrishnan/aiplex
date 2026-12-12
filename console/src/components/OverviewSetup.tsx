import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { AccessPointListRow, SincePreset } from '../api/overview'
import { countNoun, listUsageRecords, presetSince } from '../api/usage'
import ConnectWizard from './ConnectWizard'
import { CoverageBadge } from './SubjectDetailPanel'
import { ErrorPanel } from './UsageError'
import { Button, Code, Field, Notice, Panel, Section, StatusBadge, TextLink, Time, inputClass, selectClass } from './ui'

function RequestCheck({ id, since }: { id: string; since: SincePreset }) {
  const [input, setInput] = useState('')
  const request = input.trim()
  const invalid = !!request && !/^req-(?:[0-9a-f]{16}-)?[0-9]+$/.test(request)
  const matches = (record?: {access_point_id?: string; source?: string; request_id?: string}) =>
    record?.access_point_id === id && record.source === 'managed' && (!request || record.request_id === request)
  // Check the ledger only on demand. A client may send real traffic outside this screen.
  const query = useQuery({
    queryKey: ['setup-latest-request', id, since, invalid ? null : request],
    queryFn: () => listUsageRecords({ access_point_id: id, source: 'managed', since: presetSince(since), ...(request && { request_id: request }) }, 1),
    retry: false,
    enabled: false,
    gcTime: 0,
  })
  const client = useQueryClient()
  const check = async () => {
    if (invalid || query.isFetching) return
    const result = await query.refetch()
    const latest = result.data?.records?.[0]
    if (result.isSuccess && matches(latest)) {
      // The first call can arrive while Overview's summary is still fresh in cache.
      void client.invalidateQueries({ queryKey: ['overview-usage-summary', since] })
      void client.invalidateQueries({ queryKey: ['overview-subjects'] })
    }
  }
  const record = query.data?.records?.[0]
  const search = new URLSearchParams({ access_point_id: id, source: 'managed', since })
  if (request && !invalid) search.set('request_id', request)

  return (
    <div className="space-y-3">
      <form onSubmit={event => { event.preventDefault(); void check() }} className="space-y-2">
        <Field label="Request ID (optional)" announceError={false}
          error={invalid ? 'Paste the response ID starting with req-.' : undefined}>
          {control => <input {...control} className={inputClass} autoComplete="off" spellCheck={false}
            value={input} maxLength={128} placeholder="Leave blank for the latest request"
            onChange={e => setInput(e.target.value)} />}
        </Field>
        <div className="flex flex-wrap items-center gap-3">
          <Button type="submit" disabled={query.isFetching || invalid}>
            {query.isFetching ? 'Checking…' : request ? 'Check request ID' : 'Check latest request'}
          </Button>
          {!invalid && <TextLink to={`/usage?${search}`}>View managed requests</TextLink>}
        </div>
      </form>
      <div aria-live="polite" className="break-words text-sm">
        {!invalid && !query.isFetching && query.isFetchedAfterMount && (
          query.isError ? <ErrorPanel error={query.error} what="the managed request" onRetry={check} />
            : !record ? (
              <p className="text-muted">{query.data?.next_cursor
                ? 'No match on this page. Open managed requests to search older records.'
                : 'No matching record yet. Allow a few seconds for the ledger to update, then check again.'}</p>
            ) : !matches(record) ? (
              <Notice tone="warning">The returned record does not match the request filters.</Notice>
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
            <p className="text-muted">Find the latest managed record in the last {since}, or paste the <Code>X-Aiplex-Request-Id</Code> response header.</p>
            {local && hasCoverage(selected) && (
              <div className="flex flex-wrap items-center gap-2 text-muted">
                Local mock stack only
                <Code copyText="aiplex dev try" copyLabel="local test command">aiplex dev try</Code>
              </div>
            )}
            <RequestCheck key={id} id={id} since={since} />
          </Section>
        </div>
      </Panel>
      {connecting && <ConnectWizard accessPointId={connecting} onClose={() => setConnecting(null)} />}
    </Section>
  )
}
