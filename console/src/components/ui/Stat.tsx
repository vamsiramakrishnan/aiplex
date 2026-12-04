import type { ReactNode } from 'react'

/** A metric. `value` is one figure; `lines` is a list of figures (one per currency, say) shown one under the other. */
export function Stat({ label, value, lines, detail }: { label: string; value?: ReactNode; lines?: ReactNode[]; detail?: ReactNode }) {
  return (
    <div className="rounded-md border border-line p-4">
      <p className="text-xs text-muted">{label}</p>
      {lines
        ? <ul className="mt-1 text-base font-semibold tracking-tight tabular-nums text-fg">{lines.map((line, i) => <li key={i}>{line}</li>)}</ul>
        : <div className="mt-1 text-2xl font-semibold tracking-tight tabular-nums text-fg">{value}</div>}
      {detail && <div className="mt-1 text-xs text-muted">{detail}</div>}
    </div>
  )
}
