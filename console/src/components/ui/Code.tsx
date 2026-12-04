import type { ReactNode } from 'react'
import CopyButton from './CopyButton'

/** An identifier, path or URL. Long values wrap at any character instead of widening the page. */
export function Code({ children, title }: { children: ReactNode; title?: string }) {
  return <code title={title} className="rounded-md bg-surface px-1 py-0.5 font-mono text-xs text-fg [overflow-wrap:anywhere]">{children}</code>
}

/** A block of monospace text; `maxHeight` (sm 16rem, md 24rem, lg 32rem) scrolls a long one. It is a tab stop so a keyboard can scroll a long line; `label` names it for screen readers. */
const MAX_HEIGHT = { sm: ' max-h-64 overflow-y-auto', md: ' max-h-96 overflow-y-auto', lg: ' max-h-[32rem] overflow-y-auto' }

export function CodeBlock({ children, copyText, copyLabel, label, maxHeight }: { children: ReactNode; copyText?: string; copyLabel?: string; label?: string; maxHeight?: 'sm' | 'md' | 'lg' }) {
  return (
    <div className="relative">
      <pre tabIndex={0} aria-label={label} className={'overflow-x-auto rounded-md border border-line bg-surface p-3 font-mono text-xs text-fg' + (copyText !== undefined ? ' pr-20' : '') + (maxHeight ? MAX_HEIGHT[maxHeight] : '')}>{children}</pre>
      {copyText !== undefined && <div className="absolute right-2 top-2"><CopyButton text={copyText} label={copyLabel ?? 'text'} /></div>}
    </div>
  )
}
