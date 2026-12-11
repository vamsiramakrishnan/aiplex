import type { ReactNode, TdHTMLAttributes, ThHTMLAttributes } from 'react'

export function Table({ children, caption, className, compact = false }: { children: ReactNode; caption?: string; className?: string; compact?: boolean }) {
  return (
    <div className={'overflow-x-auto rounded-md border border-line ' + (className ?? '')}>
      <table className={'w-full border-collapse text-sm [&_tbody_tr:last-child>*]:border-b-0' + (compact ? ' [&_th]:px-2 [&_td]:px-2' : '')}>
        {caption && <caption className="sr-only">{caption}</caption>}
        {children}
      </table>
    </div>
  )
}

/**
 * A column header, or with `rowHeader` the header cell of a row (scope="row"). A row header names its row, so it
 * reads like the cells beside it (text-sm, normal weight, text-fg, baseline-aligned), not like a column header.
 */
export function Th({ children, align, rowHeader, wrap, className, ...rest }: ThHTMLAttributes<HTMLTableCellElement> & { align?: 'left' | 'right'; rowHeader?: boolean; wrap?: boolean }) {
  const look = rowHeader ? 'align-baseline bg-canvas text-sm font-normal text-fg ' : 'bg-surface text-xs font-medium text-muted '
  return (
    <th scope={rowHeader ? 'row' : 'col'} {...rest} className={'border-b border-line px-3 py-2 ' + look + (wrap ? '[overflow-wrap:anywhere] ' : '') + (align === 'right' ? 'text-right' : 'text-left') + (className ? ' ' + className : '')}>
      {children}
    </th>
  )
}

/**
 * A cell. Cells of a row share a text baseline. `mono` is an identifier: it does not wrap (a short ID, model,
 * protocol or task type), so shorten a value that can be long with ShortId, or pass `wrap` for one that must be read
 * whole (a URL, a subject), which then breaks at any character.
 */
export function Td({ children, align, numeric, mono, wrap, muted, className, ...rest }: TdHTMLAttributes<HTMLTableCellElement> & { align?: 'left' | 'right'; numeric?: boolean; mono?: boolean; wrap?: boolean; muted?: boolean }) {
  const cls = 'border-b border-line px-3 py-2 align-baseline '
    + (numeric || align === 'right' ? 'text-right tabular-nums ' : '')
    + (mono ? 'font-mono text-xs ' + (wrap ? '[overflow-wrap:anywhere] ' : 'whitespace-nowrap ') : '')
    + (muted ? 'text-muted' : 'text-fg')
    + (className ? ' ' + className : '')
  return <td {...rest} className={cls}>{children}</td>
}
