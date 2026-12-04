import * as usage from '../api/usage'
import type { APSummaryGroup } from '../api/accessPointUsage'
import { unreportedText } from './OverviewUsageCells'
import { Stat, Table, Td, Th } from './ui'

const muted = 'text-xs text-muted'
const UNKNOWN = usage.UNKNOWN

function tokenCell(g: APSummaryGroup, name: usage.TokenCounter): string {
  const sum = g.tokens[name]
  if (sum === undefined) return UNKNOWN
  const missing = g.tokens_unknown[name]
  return missing !== undefined && usage.toBig(missing) > 0n ? `${usage.formatCount(sum)} (${unreportedText(missing)})` : usage.formatCount(sum)
}

/** Headline totals over groups that partition the records. Unknown stays unknown; currencies are never merged. */
export function UsageHeadline({ groups, label }: { groups: APSummaryGroup[]; label: string }) {
  const costs = usage.sumCosts(groups)
  const input = usage.tokenHeadline(groups, 'input_tokens')
  const output = usage.tokenHeadline(groups, 'output_tokens')
  const requests = usage.sumCounts(groups.map(g => g.requests))
  const unknownCost = usage.sumCounts(groups.map(g => g.unknown_cost_records))
  const unreported = (t: usage.TokenHeadline) => (t.reported && t.unknownRecords > 0n ? unreportedText(t.unknownRecords.toString()) : null)
  const tokenNotes = [unreported(input) && `Input ${unreported(input)}`, unreported(output) && `Output ${unreported(output)}`].filter(Boolean)
  // No records at all is a real zero; records that reported nothing are unknown.
  const empty = groups.length === 0
  const tokenValue = empty ? '0' : input.reported || output.reported
    ? `${input.reported ? usage.formatCount(input.total.toString()) : UNKNOWN} in · ${output.reported ? usage.formatCount(output.total.toString()) : UNKNOWN} out`
    : UNKNOWN
  return (
    <div aria-label={label} className="grid gap-4 md:grid-cols-3">
      <div role="group" aria-label="Requests"><Stat label="Requests" value={usage.formatCount(requests.toString())} /></div>
      <div role="group" aria-label="Tokens"><Stat label="Tokens" value={tokenValue} detail={tokenNotes.length > 0 ? tokenNotes.join(' · ') : undefined} /></div>
      <div role="group" aria-label="Cost"><Stat
        label="Cost (per currency and basis)"
        value={costs.length === 0 ? (empty ? '0' : UNKNOWN) : <ul className="text-base">{costs.map(c => <li key={`${c.currency}-${c.basis}`}>{usage.formatTotal(c)} <span className={muted + ' font-normal'}>{c.basis}</span></li>)}</ul>}
        detail={unknownCost > 0n ? `${usage.countNoun(unknownCost.toString(), 'record')} ${usage.countVerb(unknownCost.toString())} unknown cost and are not counted above.` : undefined}
      /></div>
    </div>
  )
}

/** One row per group: requests, tokens, cost (with currency and basis), unknown counts. */
export default function UsageSummaryTable({ groups, keyField, heading }: {
  groups: APSummaryGroup[]
  keyField: 'caller_kind' | 'model_id' | 'tool_name' | 'access_point_id'
  heading: string
}) {
  const max = groups.reduce((m, g) => Math.max(m, Number(g.requests)), 0)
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
          const width = max > 0 ? Math.max(2, Math.round((Number(g.requests) / max) * 100)) : 0
          const unknownUsage = usage.toBig(g.unknown_usage_records), unknownCost = usage.toBig(g.unknown_cost_records)
          return (
            <tr key={`${g.key[keyField] ?? ''}-${i}`}>
              <Th rowHeader className="align-top text-sm font-normal text-fg">{g.key[keyField] || '(none)'}</Th>
              <Td numeric>
                <div>{usage.formatCount(g.requests)}</div>
                <div aria-hidden="true" className="ml-auto mt-1 h-1.5 w-24 rounded-md bg-surface"><div className="h-1.5 rounded-md bg-muted" style={{ width: `${width}%` }} /></div>
              </Td>
              <Td numeric>{tokenCell(g, 'input_tokens')}</Td>
              <Td numeric>{tokenCell(g, 'output_tokens')}</Td>
              <Td numeric>{g.cost.length === 0 ? UNKNOWN : g.cost.map(c => <div key={`${c.currency}-${c.basis}`}>{usage.formatTotal(c)} <span className={muted}>{c.basis}</span></div>)}</Td>
              <Td className="text-xs">{unknownUsage === 0n && unknownCost === 0n ? '—' : <span>usage: {usage.formatCount(g.unknown_usage_records)}<br />cost: {usage.formatCount(g.unknown_cost_records)}</span>}</Td>
            </tr>
          )
        })}
      </tbody>
    </Table>
  )
}
