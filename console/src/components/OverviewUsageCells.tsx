import { UNKNOWN, countNoun, formatCount, formatTotal, type Count } from '../api/usage'
import type { OverviewUsage, OverviewUsageGroup } from '../api/overview'
import { EmptyState, Table, Td, Th, Time } from './ui'

function parseCountBig(v: Count | null | undefined): bigint | null {
  if (v === null || v === undefined) return null
  try {
    return typeof v === 'bigint' ? v : BigInt(String(v).trim())
  } catch {
    return null
  }
}

function recordPresence(u: OverviewUsage): 'yes' | 'no' | 'unknown' {
  const n = parseCountBig(u.records)
  if (n === null) return 'unknown'
  return n > 0n ? 'yes' : 'no'
}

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
export function CountCell({ text, missing, note }: { text: string; missing?: Count | null; note?: string }) {
  const n = parseCountBig(missing)
  return <>
    <div>{text}</div>
    {n !== null && n > 0n && <div className="whitespace-nowrap text-xs text-muted">{unreportedText(missing!)}</div>}
    {note && <div className="whitespace-nowrap text-xs text-muted">{note}</div>}
  </>
}
const unreported = (u: OverviewUsage, name: string): bigint | null => {
  const missing = u.tokens_unknown?.[name]
  if (missing === undefined) return 0n
  return parseCountBig(missing)
}

/** "4 in · 20 out"; records that did not report a counter are called out on a muted second line. */
export function TokensText({ usage }: { usage: OverviewUsage | null | undefined }) {
  if (!usage) return <>{UNKNOWN}</>
  const presence = recordPresence(usage)
  if (presence === 'no') return <>—</>
  const input = counterValue(usage, 'input_tokens')
  const output = counterValue(usage, 'output_tokens')
  if (input === UNKNOWN && output === UNKNOWN) return <>{UNKNOWN}</>
  // Input and output usually miss the same records: say so once. When they differ, name the counter.
  const inMissing = unreported(usage, 'input_tokens')
  const outMissing = unreported(usage, 'output_tokens')
  let missing: string | null = null
  if (inMissing === null || outMissing === null) {
    missing = 'unreported usage count unknown'
  } else if (inMissing === outMissing) {
    missing = inMissing > 0n ? unreportedText(inMissing.toString()) : null
  } else {
    missing = [
      inMissing > 0n && `Input ${unreportedText(inMissing.toString())}`,
      outMissing > 0n && `Output ${unreportedText(outMissing.toString())}`,
    ]
      .filter(Boolean)
      .join(' · ') || null
  }
  return (
    <>
      <div>{`${input} in · ${output} out`}</div>
      {missing && <div className="whitespace-nowrap text-xs text-muted">{missing}</div>}
    </>
  )
}

/** One line per currency: the amount and its basis (settled, estimated, reported, cached), muted. Unpriced records are the only second line. Currencies are never summed. */
export function CostText({ usage }: { usage: OverviewUsage | null | undefined }) {
  if (!usage) return <>{UNKNOWN}</>
  const presence = recordPresence(usage)
  const costs = usage.cost ?? []
  const unknownCost = parseCountBig(usage.unknown_cost_records)
  const cachedCount = parseCountBig(usage.cached_response_records)

  if (costs.length === 0) {
    if (unknownCost === 0n && cachedCount !== null && cachedCount > 0n) {
      return <>none charged <span className="text-xs text-muted">({countNoun(cachedCount.toString(), 'cached response')})</span></>
    }
    if (presence === 'no') return <>—</>
    return <>{UNKNOWN}</>
  }
  return (
    <>
      {costs.map(c => <div key={`${c.currency}-${c.basis}`} className="whitespace-nowrap">{formatTotal(c)} <span className="text-xs text-muted">{c.basis}</span></div>)}
      {unknownCost === null && usage.unknown_cost_records === null && <div className="whitespace-nowrap text-xs text-muted">unpriced count unknown</div>}
      {unknownCost !== null && unknownCost > 0n && <div className="whitespace-nowrap text-xs text-muted">+{countNoun(usage.unknown_cost_records, 'record')} unpriced</div>}
    </>
  )
}

/** When a caller was last seen in the ledger: the time, "never seen in ledger" when confirmed not found, or "unknown" when state is unknown. */
export function LastSeen({ value, state }: { value: string | null | undefined; state?: string | null }) {
  if (value) return <Time value={value} />
  if (state === 'unknown') return <>{UNKNOWN}</>
  return <>never seen in ledger</>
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
