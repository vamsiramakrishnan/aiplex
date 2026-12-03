import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'

type Module = 'mcplex' | 'a2aplex' | 'llmplex' | 'quotaplex' | 'clientplex' | 'skillsplex'

const DOT: Record<Module, string> = {
  mcplex: 'bg-module-mcplex',
  a2aplex: 'bg-module-a2aplex',
  llmplex: 'bg-module-llmplex',
  quotaplex: 'bg-module-quotaplex',
  clientplex: 'bg-module-clientplex',
  skillsplex: 'bg-module-skillsplex',
}

export function PageHeader({ title, description, actions, back, module, meta }: {
  title: string
  description?: ReactNode
  actions?: ReactNode
  back?: { to: string; label: string }
  module?: Module
  meta?: ReactNode
}) {
  return (
    <header className="space-y-2">
      {back && (
        <Link to={back.to} className="inline-flex items-center gap-1 text-sm text-muted hover:text-fg">
          <span aria-hidden="true">←</span>{back.label}
        </Link>
      )}
      <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-3">
        <div className="min-w-0 space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            {module && <span aria-hidden="true" className={'h-2 w-2 shrink-0 rounded-full ' + DOT[module]} />}
            <h1 className="text-xl font-semibold tracking-tight text-fg">{title}</h1>
            {meta}
          </div>
          {description && <p className="max-w-3xl text-sm text-muted">{description}</p>}
        </div>
        {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
      </div>
    </header>
  )
}
