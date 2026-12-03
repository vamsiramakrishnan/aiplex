import { UNKNOWN, countNoun, formatCount, formatTotal } from '../api/usage'
import type { OverviewUsage, OverviewUsageGroup } from '../api/overview'
import { EmptyState, Table, Td, Th } from './ui'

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
const unreported = (u: OverviewUsage, name: string, label: string): string | null => {
  const missing = u.tokens_unknown?.[name]
  return missing !== undefined && Number(missing) > 0 ? `+${formatCount(missing)} ${label}` : null
}

/** "4 in · 20 out"; records that did not report a counter are called out on a muted second line. */
export function TokensText({ usage }: { usage: OverviewUsage | null | undefined }) {
  if (!usage) return <>{UNKNOWN}</>
  if (!hasRecords(usage)) return <>—</>
  const input = counterValue(usage, 'input_tokens')
  const output = counterValue(usage, 'output_tokens')
  const missing = [unreported(usage, 'input_tokens', 'input'), unreported(usage, 'output_tokens', 'output')].filter(Boolean)
  return (
    <>
      <div>{input === UNKNOWN && output === UNKNOWN ? UNKNOWN : `${input} in · ${output} out`}</div>
      {missing.length > 0 && <div className="whitespace-nowrap text-xs text-muted">{missing.join(', ')} unreported</div>}
    </>
  )
}

/** One amount per currency; the basis (settled, estimated) and any unpriced records are called out on a muted second line. Currencies are never summed. */
export function CostText({ usage }: { usage: OverviewUsage | null | undefined }) {
  if (!usage) return <>{UNKNOWN}</>
  const costs = usage.cost ?? []
  if (costs.length === 0) return <>{hasRecords(usage) ? UNKNOWN : '—'}</>
  const notes = costs.map(c => (costs.length > 1 ? `${c.currency} ${c.basis}` : c.basis))
  if (Number(usage.unknown_cost_records) > 0) notes.push(`+${countNoun(usage.unknown_cost_records, 'record')} with unknown cost`)
  return (
    <>
      {costs.map(c => <div key={`${c.currency}-${c.basis}`} className="whitespace-nowrap">{formatTotal(c)}</div>)}
      {notes.map(n => <div key={n} className="whitespace-nowrap text-xs text-muted">{n}</div>)}
    </>
  )
}

export function lastSeenText(iso: string | null | undefined): string {
  if (!iso) return 'never seen in ledger'
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString()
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
