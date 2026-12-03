import type { ReactNode } from 'react'

export function EmptyState({ children, action }: { children: ReactNode; action?: ReactNode }) {
  return (
    <div className="rounded-md border border-line px-4 py-6 text-sm text-muted">
      <div>{children}</div>
      {action && <div className="mt-3">{action}</div>}
    </div>
  )
}
