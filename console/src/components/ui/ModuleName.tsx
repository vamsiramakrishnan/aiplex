import { metaOf } from '../../moduleMeta'

/** The small dot that identifies a module. Decorative: the name is always written beside it. */
export function ModuleDot({ module }: { module: string }) {
  return <span aria-hidden="true" className={'h-2 w-2 shrink-0 rounded-full ' + metaOf(module).dot} />
}

/** A module's dot and label, from moduleMeta: the one way to name a module in a list or a row. */
export function ModuleName({ module }: { module: string }) {
  return <span className="inline-flex items-center gap-2"><ModuleDot module={module} />{metaOf(module).label}</span>
}
