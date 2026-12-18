import { useEffect, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { ModuleDot } from './ModuleName'

export function PageHeader({ title, description, actions, back, module, meta }: {
  title: string
  description?: ReactNode
  actions?: ReactNode
  /**
   * The way back to the parent screen. Set `breadcrumbs` when the route also has breadcrumbs: the top bar shows those
   * from the lg width, so the link shows only below it, and the way back is stated once.
   */
  back?: { to: string; label: string; breadcrumbs?: boolean }
  /** A module name from moduleMeta; shows the module's dot before the title. */
  module?: string
  meta?: ReactNode
}) {
  useEffect(() => {
    const original = document.title
    document.title = title + ' · AIPlex'
    return () => { document.title = original }
  }, [title])
  return (
    <header>
      {back && (
        <Link to={back.to} className={'inline-flex items-center gap-1 text-sm text-muted hover:text-fg' + (back.breadcrumbs ? ' lg:hidden' : '')}>
          <span aria-hidden="true">←</span>{back.label}
        </Link>
      )}
      <div className={'flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between sm:gap-6' + (back ? ' mt-2' : '')}>
        <div className="min-w-0 space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            {module && <ModuleDot module={module} />}
            <h1 className="text-xl font-semibold tracking-tight text-fg">{title}</h1>
            {meta}
          </div>
          {description && <p className="max-w-3xl text-sm text-muted">{description}</p>}
        </div>
        {actions && <div className="flex shrink-0 flex-wrap items-center gap-2">{actions}</div>}
      </div>
    </header>
  )
}
