import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { accessPointUsageSummary, type APGroupField } from '../api/accessPointUsage'
import { TIME_PRESETS, presetSince, type TimePreset } from '../api/usage'
import { ErrorPanel } from './UsageError'
import { UsageTruncationNotice } from './UsageTruncationNotice'
import UsageSummaryTable, { UsageHeadline } from './UsageSummaryTable'
import { EmptyState, Field, Loading, Section, selectClass } from './ui'

function UsageBy({ accessPointId, groupBy, heading, title, since, headline }: { accessPointId: string; groupBy: APGroupField; heading: string; title: string; since: string | undefined; headline?: boolean }) {
  const query = useQuery({
    queryKey: ['access-point-usage', accessPointId, groupBy, since ?? ''],
    queryFn: () => accessPointUsageSummary(accessPointId, [groupBy], since ? { since } : {}),
  })
  let body
  if (query.isPending) body = <Loading label={`Loading usage by ${heading.toLowerCase()}`} />
  else if (query.isError) body = <ErrorPanel error={query.error} what="usage for this access point" onRetry={() => void query.refetch()} />
  else {
    const { groups, truncated, records_scanned, completeness, excluded_correlated_reported, notes } = query.data
    body = (
      <>
        {!headline && (
          <UsageTruncationNotice
            truncated={truncated}
            recordsScanned={records_scanned}
            completeness={completeness}
            excludedCorrelatedReported={excluded_correlated_reported}
            notes={notes}
            subject="Access point usage"
          />
        )}
        {groups.length === 0 ? <EmptyState>No {heading.toLowerCase()} usage recorded in this window.</EmptyState> : (
          <>
            {headline && (
              <UsageHeadline
                groups={groups}
                label="Access point usage totals"
                truncated={truncated}
                recordsScanned={records_scanned}
                completeness={completeness}
                excludedCorrelatedReported={excluded_correlated_reported}
                notes={notes}
              />
            )}
            <UsageSummaryTable groups={groups} keyField={groupBy} heading={heading} />
          </>
        )}
      </>
    )
  }
  return <Section level={3} title={title}>{body}</Section>
}

/** Usage of one access point: totals and breakdowns by caller kind, model and tool. */
export default function AccessPointUsagePanel({ accessPointId }: { accessPointId: string }) {
  const [preset, setPreset] = useState<TimePreset>('24h')
  // Resolved when the preset changes so query keys stay stable between renders.
  const [since, setSince] = useState(() => presetSince('24h'))
  return (
    <Section
      title="Usage"
      description={`Requests, tokens and cost of this access point in the ${TIME_PRESETS.find(p => p.id === preset)?.label.toLowerCase() ?? 'selected window'}.`}
      actions={
        <Field label="Time range">
          {c => (
            <select {...c} value={preset} onChange={e => { const p = e.target.value as TimePreset; setPreset(p); setSince(presetSince(p)) }} className={selectClass + ' w-auto'}>
              {TIME_PRESETS.map(p => <option key={p.id} value={p.id}>{p.label}</option>)}
            </select>
          )}
        </Field>
      }
    >
      <UsageBy accessPointId={accessPointId} groupBy="caller_kind" heading="Caller kind" title="By caller kind" since={since} headline />
      <UsageBy accessPointId={accessPointId} groupBy="model_id" heading="Model" title="By model" since={since} />
      <UsageBy accessPointId={accessPointId} groupBy="tool_name" heading="Tool" title="By tool" since={since} />
    </Section>
  )
}
