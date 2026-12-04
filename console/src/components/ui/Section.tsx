import { useId } from 'react'
import type { ReactNode } from 'react'

export function Section({ title, description, actions, level = 2, id, children, className }: {
  title: string
  description?: ReactNode
  actions?: ReactNode
  level?: 2 | 3 | 4
  id?: string
  children?: ReactNode
  className?: string
}) {
  const generated = useId()
  const headingId = id ?? generated
  return (
    <section aria-labelledby={headingId} className={'space-y-3 ' + (className ?? '')}>
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between sm:gap-x-4">
        <div className="min-w-0 space-y-1">
          {level === 2
            ? <h2 id={headingId} className="text-base font-semibold text-fg">{title}</h2>
            : level === 3
              ? <h3 id={headingId} className="text-sm font-semibold text-fg">{title}</h3>
              : <h4 id={headingId} className="text-sm font-medium text-fg">{title}</h4>}
          {description && <p className="max-w-3xl text-sm text-muted">{description}</p>}
        </div>
        {actions && <div className="flex shrink-0 flex-wrap items-center gap-2">{actions}</div>}
      </div>
      {children}
    </section>
  )
}
