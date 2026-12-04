import type { ReactNode } from 'react'

export function Badge({ children, title }: { children: ReactNode; title?: string }) {
  return <span title={title} className="inline-flex items-center whitespace-nowrap rounded-md border border-line px-1.5 py-0.5 text-xs text-muted">{children}</span>
}
