import { Fragment } from 'react'
import type { ReactNode } from 'react'

export function DescriptionList({ items }: { items: readonly { term: ReactNode; detail: ReactNode }[] }) {
  return (
    <dl className="grid grid-cols-[max-content_1fr] gap-x-6 gap-y-1.5 text-sm">
      {items.map((item, i) => (
        <Fragment key={i}>
          <dt className="text-muted">{item.term}</dt>
          <dd className="min-w-0 break-words text-fg">{item.detail}</dd>
        </Fragment>
      ))}
    </dl>
  )
}
