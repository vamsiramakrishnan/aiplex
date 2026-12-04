import { UNKNOWN, countNoun, formatCount, formatTotal, type Count } from '../api/usage'
import type { OverviewUsage, OverviewUsageGroup } from '../api/overview'
import { EmptyState, Table, Td, Th, Time } from './ui'

const hasRecords = (u: OverviewUsage) => Number(u.records) > 0 || (typeof u.records === 'string' && u.records !== '0')

/** Requests, or "unknown" when the server sent no usage. */
export function RequestsText({ usage }: { usage: OverviewUsage | null | undefined }) {
  return <>{usage ? formatCount(usage.requests) : UNKNOWN}</>
}

/** A counter nobody reported is unknown, never 0. */
const counterValue = (u: OverviewUsage, name: string): string => {
  const v = u.tokens?.[name]
  return v === undefined || v === null ? UNKNOWN : formatCount(v)
}
/** tokens_unknown counts records, not tokens: "+8 records unreported". The one phrasing for it. */
export const unreportedText = (n: Count): string => `+${countNoun(n, 'record')} unreported`
/** A figure with, on its own muted line, how many records did not report it. `note` is another muted line, such as a usage bound. */
export function CountCell({ text, missing, note }: { text: string; missing?: Count; note?: string }) {
  const n = missing === undefined ? 0 : Number(missing)
  return <>
    <div>{text}</div>
    {n > 0 && <div className="whitespace-nowrap text-xs text-muted">{unreportedText(missing!)}</div>}
    {note && <div className="whitespace-nowrap text-xs text-muted">{note}</div>}
  </>
}
const unreported = (u: OverviewUsage, name: string): number => {
  const missing = u.tokens_unknown?.[name]
  return missing !== undefined && Number(missing) > 0 ? Number(missing) : 0
}

/** "4 in · 20 out"; records that did not report a counter are called out on a muted second line. */
export function TokensText({ usage }: { usage: OverviewUsage | null | undefined }) {
  if (!usage) return <>{UNKNOWN}</>
  if (!hasRecords(usage)) return <>—</>
  const input = counterValue(usage, 'input_tokens')
  const output = counterValue(usage, 'output_tokens')
  // Input and output usually miss the same records: say so once. When they differ, name the counter.
  const inMissing = unreported(usage, 'input_tokens')
  const outMissing = unreported(usage, 'output_tokens')
  const missing = inMissing === outMissing
    ? (inMissing > 0 ? unreportedText(inMissing) : null)
    : [inMissing > 0 && `Input ${unreportedText(inMissing)}`, outMissing > 0 && `Output ${unreportedText(outMissing)}`].filter(Boolean).join(' · ')
  return (
    <>
      <div>{input === UNKNOWN && output === UNKNOWN ? UNKNOWN : `${input} in · ${output} out`}</div>
      {missing && <div className="whitespace-nowrap text-xs text-muted">{missing}</div>}
    </>
  )
}

/** One line per currency: the amount and its basis (settled, estimated), muted. Unpriced records are the only second line. Currencies are never summed. */
export function CostText({ usage }: { usage: OverviewUsage | null | undefined }) {
  if (!usage) return <>{UNKNOWN}</>
  const costs = usage.cost ?? []
  if (costs.length === 0) return <>{hasRecords(usage) ? UNKNOWN : '—'}</>
  return (
    <>
      {costs.map(c => <div key={`${c.currency}-${c.basis}`} className="whitespace-nowrap">{formatTotal(c)} <span className="text-xs text-muted">{c.basis}</span></div>)}
      {Number(usage.unknown_cost_records) > 0 && <div className="whitespace-nowrap text-xs text-muted">+{countNoun(usage.unknown_cost_records, 'record')} unpriced</div>}
    </>
  )
}

/** When a caller was last seen in the ledger: the time, or "never seen in ledger" when the ledger has no record of it. */
export function LastSeen({ value }: { value: string | null | undefined }) {
  return value ? <Time value={value} /> : <>never seen in ledger</>
}

/** Usage grouped by model or tool, with the same unknown-vs-zero rules. */
export function UsageGroupsTable({ groups, field, heading }: { groups: OverviewUsageGroup[] | null; field: string; heading: string }) {
  if (!groups || groups.length === 0) return <EmptyState>No {heading.toLowerCase()} usage in this window.</EmptyState>
  return (
    <Table caption={`Usage by ${heading.toLowerCase()}`}>
      <thead>
        <tr><Th>{heading}</Th><Th align="right">Requests</Th><Th align="right">Tokens</Th><Th align="right">Cost</Th></tr>
      </thead>
      <tbody>
        {groups.map((g, i) => (
          <tr key={`${g.key[field]}-${i}`}>
            <Td mono>{g.key[field] || '(none)'}</Td>
            <Td numeric><RequestsText usage={g.usage} /></Td>
            <Td numeric><TokensText usage={g.usage} /></Td>
            <Td numeric><CostText usage={g.usage} /></Td>
          </tr>
        ))}
      </tbody>
    </Table>
  )
}
