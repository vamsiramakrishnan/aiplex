import type { ReactNode } from 'react'
import CopyButton from './CopyButton'

/** An identifier, path or URL. Long values wrap at any character instead of widening the page. */
export function Code({ children, title }: { children: ReactNode; title?: string }) {
  return <code title={title} className="rounded-md bg-surface px-1 py-0.5 font-mono text-xs text-fg [overflow-wrap:anywhere]">{children}</code>
}

/** A block of monospace text. It is a tab stop so a keyboard can scroll a long line; `label` names it for screen readers. */
export function CodeBlock({ children, copyText, copyLabel, label }: { children: ReactNode; copyText?: string; copyLabel?: string; label?: string }) {
  return (
    <div className="relative">
      <pre tabIndex={0} aria-label={label} className={'overflow-x-auto rounded-md border border-line bg-surface p-3 font-mono text-xs text-fg' + (copyText !== undefined ? ' pr-20' : '')}>{children}</pre>
      {copyText !== undefined && <div className="absolute right-2 top-2"><CopyButton text={copyText} label={copyLabel ?? 'text'} /></div>}
    </div>
  )
}
