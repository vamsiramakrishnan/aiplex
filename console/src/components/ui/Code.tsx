import type { ReactNode } from 'react'
import CopyButton from './CopyButton'

export function Code({ children, title }: { children: ReactNode; title?: string }) {
  return <code title={title} className="rounded-md bg-surface px-1 py-0.5 font-mono text-xs text-fg">{children}</code>
}

export function CodeBlock({ children, copyText, copyLabel }: { children: ReactNode; copyText?: string; copyLabel?: string }) {
  return (
    <div className="relative">
      <pre className={'overflow-x-auto rounded-md border border-line bg-surface p-3 font-mono text-xs text-fg' + (copyText !== undefined ? ' pr-20' : '')}>{children}</pre>
      {copyText !== undefined && <div className="absolute right-2 top-2"><CopyButton text={copyText} label={copyLabel ?? 'text'} /></div>}
    </div>
  )
}
