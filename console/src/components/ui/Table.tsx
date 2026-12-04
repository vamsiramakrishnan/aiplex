import type { ReactNode, TdHTMLAttributes, ThHTMLAttributes } from 'react'

export function Table({ children, caption, className }: { children: ReactNode; caption?: string; className?: string }) {
  return (
    <div className={'overflow-x-auto rounded-md border border-line ' + (className ?? '')}>
      <table className="w-full border-collapse text-sm [&_tbody_tr:last-child>*]:border-b-0">
        {caption && <caption className="sr-only">{caption}</caption>}
        {children}
      </table>
    </div>
  )
}

/**
 * A column header, or with `rowHeader` the header cell of a row (scope="row"). A row header names its row, so it
 * reads like the cells beside it (text-sm, normal weight, text-fg, top-aligned), not like a column header.
 */
export function Th({ children, align, rowHeader, className, ...rest }: ThHTMLAttributes<HTMLTableCellElement> & { align?: 'left' | 'right'; rowHeader?: boolean }) {
  const look = rowHeader ? 'align-top bg-canvas text-sm font-normal text-fg ' : 'bg-surface text-xs font-medium text-muted '
  return (
    <th scope={rowHeader ? 'row' : 'col'} {...rest} className={'border-b border-line px-3 py-2 ' + look + (align === 'right' ? 'text-right' : 'text-left') + (className ? ' ' + className : '')}>
      {children}
    </th>
  )
}

export function Td({ children, align, numeric, mono, muted, className, ...rest }: TdHTMLAttributes<HTMLTableCellElement> & { align?: 'left' | 'right'; numeric?: boolean; mono?: boolean; muted?: boolean }) {
  const cls = 'border-b border-line px-3 py-2 align-top '
    + (numeric || align === 'right' ? 'text-right tabular-nums ' : '')
    + (mono ? 'font-mono text-xs ' : '')
    + (muted ? 'text-muted' : 'text-fg')
    + (className ? ' ' + className : '')
  return <td {...rest} className={cls}>{children}</td>
}
