import type { ReactNode } from 'react'
import CopyButton from './CopyButton'

/**
 * An identifier, path or URL. Long values wrap at any character instead of widening the page; `nowrap` keeps a short
 * identifier whole (use it in a table cell). With `copyText` a Copy button sits beside it.
 */
export function Code({ children, title, nowrap, copyText, copyLabel }: { children: ReactNode; title?: string; nowrap?: boolean; copyText?: string; copyLabel?: string }) {
  const code = <code title={title} className={'rounded-md bg-surface px-1 py-0.5 font-mono text-xs text-fg ' + (nowrap ? 'whitespace-nowrap' : '[overflow-wrap:anywhere]')}>{children}</code>
  if (copyText === undefined) return code
  return <span className="inline-flex flex-wrap items-center gap-2">{code}<CopyButton text={copyText} label={copyLabel ?? 'text'} /></span>
}

/** A block of monospace text; `maxHeight` (sm 16rem, md 24rem, lg 32rem) scrolls a long one. It is a tab stop so a keyboard can scroll a long line; `label` names it for screen readers. The Copy button sits above the block, outside the scrolling area. */
const MAX_HEIGHT = { sm: ' max-h-64 overflow-y-auto', md: ' max-h-96 overflow-y-auto', lg: ' max-h-[32rem] overflow-y-auto' }

export function CodeBlock({ children, copyText, copyLabel, label, maxHeight }: { children: ReactNode; copyText?: string; copyLabel?: string; label?: string; maxHeight?: 'sm' | 'md' | 'lg' }) {
  return (
    <div className="space-y-1.5">
      {copyText !== undefined && <div className="flex justify-end"><CopyButton text={copyText} label={copyLabel ?? 'text'} /></div>}
      <pre tabIndex={0} aria-label={label} className={'overflow-x-auto rounded-md border border-line bg-surface p-3 font-mono text-xs text-fg' + (maxHeight ? MAX_HEIGHT[maxHeight] : '')}>{children}</pre>
    </div>
  )
}
