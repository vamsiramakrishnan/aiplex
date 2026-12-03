import type { ReactNode } from 'react'

export function Page({ children }: { children: ReactNode }) {
  return <div className="space-y-8">{children}</div>
}
