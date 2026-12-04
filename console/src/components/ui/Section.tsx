import { useId } from 'react'
import type { ReactNode } from 'react'

/** A titled part of a page. `as="div"` gives a heading with no landmark, for a form that needs a title but whose body sits outside it. */
export function Section({ title, description, actions, level = 2, id, as: Tag = 'section', children, className }: {
  /** Text, or a `TextLink` when the whole title opens something. */
  title: ReactNode
  description?: ReactNode
  actions?: ReactNode
  level?: 2 | 3 | 4
  id?: string
  as?: 'section' | 'div'
  children?: ReactNode
  className?: string
}) {
  const generated = useId()
  const headingId = id ?? generated
  return (
    <Tag aria-labelledby={Tag === 'section' ? headingId : undefined} className={'space-y-3 ' + (className ?? '')}>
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
    </Tag>
  )
}
