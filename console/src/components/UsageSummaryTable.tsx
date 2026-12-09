import type { ReactNode } from 'react'
import * as usage from '../api/usage'
import type { APSummaryGroup } from '../api/accessPointUsage'
import { CountCell } from './OverviewUsageCells'
import { UsageTruncationNotice } from './UsageTruncationNotice'
import { Stat, Table, Td, Th } from './ui'

const muted = 'text-xs text-muted'
const UNKNOWN = usage.UNKNOWN

function safeBig(v: usage.Count | null | undefined): bigint | null {
  if (v === null || v === undefined) return null
  try {
    return usage.toBig(v)
  } catch {
    return null
  }
}

function tokenCell(g: APSummaryGroup, name: usage.TokenCounter): ReactNode {
  const sum = g.tokens[name]
  if (sum === undefined || sum === null) return UNKNOWN
  return <CountCell text={usage.formatCount(sum)} missing={g.tokens_unknown[name]} />
}

const missingOf = (t: usage.TokenHeadline): bigint => (t.reported ? t.unknownRecords : 0n)
/** "5 records with unreported input and output", or one clause per counter when the counts differ. Null when every record reported. */
export function tokenUnreportedNote(input: usage.TokenHeadline, output: usage.TokenHeadline): string | null {
  const a = missingOf(input), b = missingOf(output)
  if (a === 0n && b === 0n) return null
  if (a === b) return `${usage.countNoun(a.toString(), 'record')} with unreported input and output`
  if (a > 0n && b > 0n) return `${usage.countNoun(a.toString(), 'record')} with unreported input · ${usage.formatCount(b.toString())} with unreported output`
  return a > 0n ? `${usage.countNoun(a.toString(), 'record')} with unreported input` : `${usage.countNoun(b.toString(), 'record')} with unreported output`
}

export interface UsageHeadlineProps {
  groups: APSummaryGroup[]
  label: string
  truncated?: boolean
  recordsScanned?: usage.Count | null
  completeness?: usage.UsageCompleteness | string
  excludedCorrelatedReported?: usage.Count | null
  notes?: readonly string[]
}

/** Headline totals over groups that partition the records. Unknown stays unknown; cached stays cached; lower-bound/truncation stays explicit. */
export function UsageHeadline({
  groups,
  label,
  truncated,
  recordsScanned,
  completeness,
  excludedCorrelatedReported,
  notes,
}: UsageHeadlineProps) {
  const costs = usage.sumCosts(groups)
  const input = usage.tokenHeadline(groups, 'input_tokens')
  const output = usage.tokenHeadline(groups, 'output_tokens')
  const requests = usage.sumKnownCounts(groups.map(g => g.requests))
  const unknownCost = usage.sumKnownCounts(groups.map(g => g.unknown_cost_records))
  const cachedResponses = usage.sumCounts(groups.map(g => g.cached_response_records))
  const tokenNotes = tokenUnreportedNote(input, output)
  // No records at all is a real zero; records that reported nothing or have null counters are unknown.
  const empty = groups.length === 0
  const tokenValue = empty ? '0' : input.reported || output.reported
    ? `${input.reported ? usage.formatCount(input.total.toString()) : UNKNOWN} in · ${output.reported ? usage.formatCount(output.total.toString()) : UNKNOWN} out`
    : UNKNOWN

  const costLines: ReactNode[] =
    costs.length > 0
      ? costs.map(c => <>{usage.formatTotal(c)} <span className={muted + ' font-normal'}>{c.basis}</span></>)
      : empty
        ? ['0']
        : unknownCost.known && unknownCost.total === 0n && cachedResponses > 0n
          ? [<>none charged <span className={muted + ' font-normal'}>({usage.countNoun(cachedResponses.toString(), 'cached response')})</span></>]
          : [UNKNOWN]

  const costDetail = !unknownCost.known
    ? 'Unknown whether any records have unpriced cost.'
    : unknownCost.total > 0n
      ? `${usage.countNoun(unknownCost.total.toString(), 'record')} ${usage.countVerb(unknownCost.total.toString())} unknown cost and are not counted above.`
      : undefined

  return (
    <div className="space-y-3">
      <UsageTruncationNotice
        truncated={truncated}
        recordsScanned={recordsScanned}
        completeness={completeness}
        excludedCorrelatedReported={excludedCorrelatedReported}
        notes={notes}
        subject={label}
      />
      <div aria-label={label} className="grid gap-4 md:grid-cols-3">
        <div role="group" aria-label="Requests" className="grid">
          <Stat
            label="Requests"
            value={requests.known ? usage.formatCount(requests.total.toString()) : UNKNOWN}
            detail={truncated ? 'Lower bound (truncated scan)' : requests.partial ? 'Lower bound (some groups unknown)' : undefined}
          />
        </div>
        <div role="group" aria-label="Tokens" className="grid"><Stat label="Tokens" value={tokenValue} detail={tokenNotes ?? undefined} /></div>
        <div role="group" aria-label="Cost" className="grid"><Stat
          label="Cost (per currency and basis)"
          lines={costLines}
          detail={costDetail}
        /></div>
      </div>
    </div>
  )
}

/** One row per group: requests, tokens, cost (with currency and basis), unknown counts. */
export default function UsageSummaryTable({ groups, keyField, heading }: {
  groups: APSummaryGroup[]
  keyField: 'caller_kind' | 'model_id' | 'tool_name' | 'access_point_id'
  heading: string
}) {
  const max = groups.reduce((m, g) => {
    const n = Number(g.requests)
    return Number.isFinite(n) ? Math.max(m, n) : m
  }, 0)
  return (
    <Table caption={`Usage by ${heading}`}>
      <thead>
        <tr>
          <Th>{heading}</Th>
          <Th align="right">Requests</Th>
          <Th align="right">Input tokens</Th>
          <Th align="right">Output tokens</Th>
          <Th align="right">Cost</Th>
          <Th>Unknown</Th>
        </tr>
      </thead>
      <tbody>
        {groups.map((g, i) => {
          const reqNum = Number(g.requests)
          const width = max > 0 && Number.isFinite(reqNum) ? Math.max(2, Math.round((reqNum / max) * 100)) : 0
          const unknownUsage = safeBig(g.unknown_usage_records)
          const unknownCost = safeBig(g.unknown_cost_records)
          const cached = safeBig(g.cached_response_records) ?? 0n
          const costContent = g.cost.length > 0
            ? g.cost.map(c => <div key={`${c.currency}-${c.basis}`}>{usage.formatTotal(c)} <span className={muted}>{c.basis}</span></div>)
            : unknownCost === 0n && cached > 0n
              ? <>none charged <span className={muted}>({usage.countNoun(cached.toString(), 'cached response')})</span></>
              : UNKNOWN
          return (
            <tr key={`${g.key[keyField] ?? ''}-${i}`}>
              <Th rowHeader>{g.key[keyField] || '(none)'}</Th>
              <Td numeric>
                <div>{usage.formatCount(g.requests)}</div>
                <div aria-hidden="true" className="ml-auto mt-1 h-1.5 w-24 rounded-md bg-surface"><div className="h-1.5 rounded-md bg-muted" style={{ width: `${width}%` }} /></div>
              </Td>
              <Td numeric>{tokenCell(g, 'input_tokens')}</Td>
              <Td numeric>{tokenCell(g, 'output_tokens')}</Td>
              <Td numeric>{costContent}</Td>
              <Td className="text-xs">{unknownUsage === 0n && unknownCost === 0n ? '—' : <span>usage: {usage.formatCount(g.unknown_usage_records)}<br />cost: {usage.formatCount(g.unknown_cost_records)}</span>}</Td>
            </tr>
          )
        })}
      </tbody>
    </Table>
  )
}
