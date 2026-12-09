import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { presetSince, usageSummary } from '../api/usage'
import { ErrorNotice } from './Forbidden'
import UsageSummaryTable, { UsageHeadline } from './UsageSummaryTable'
import { EmptyState, Loading, Section, TextLink } from './ui'

/** Model usage and cost of the last 24 hours, from the same usage ledger `aiplex usage summary` reads. */
export default function LedgerCosts() {
  const since = useMemo(() => presetSince('24h'), [])
  const q = useQuery({ queryKey: ['llm-ledger-costs', since], queryFn: () => usageSummary({ since, plane: 'llmplex' }, ['model_id']) })
  return (
    <Section title="Cost tracking (last 24 hours)"
      description={<>Model requests, tokens and cost recorded in the usage ledger. <TextLink to="/usage">Open the full usage ledger</TextLink>.</>}>
      {q.isLoading && <Loading label="Loading usage…" />}
      {q.isError && <ErrorNotice error={q.error} need="operator" what="usage" onRetry={() => void q.refetch()} />}
      {q.data && (q.data.groups.length === 0
        ? <EmptyState>No model usage in the last 24 hours.</EmptyState>
        : (
          <>
            <UsageHeadline
              groups={q.data.groups}
              label="Model usage totals"
              truncated={q.data.truncated}
              recordsScanned={q.data.records_scanned}
              completeness={q.data.completeness}
              excludedCorrelatedReported={q.data.excluded_correlated_reported}
              notes={q.data.notes}
            />
            <UsageSummaryTable groups={q.data.groups} keyField="model_id" heading="Model" />
          </>
        ))}
    </Section>
  )
}
